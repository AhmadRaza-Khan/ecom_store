package checkout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/storelinks"
)

// StoreRoutes mounts the admin API: Settings > Checkout and Orders >
// Abandoned checkouts.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/checkout/settings", authz.Decl{Permission: authz.SettingsCheckout}, s.httpSettings)
	rt.Patch("/checkout/settings", authz.Decl{Permission: authz.SettingsCheckout}, s.httpUpdateSettings)
	rt.Get("/abandoned-checkouts", authz.Decl{Permission: authz.OrdersView}, s.httpAbandoned)
	rt.Get("/abandoned-checkouts/{id}", authz.Decl{Permission: authz.OrdersView}, s.httpAbandonedOne)
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.Settings(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.LogoURL = ""
	out, err := s.UpdateSettings(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- abandoned checkouts ----------

type AbandonedSummary struct {
	ID          uuid.UUID  `json:"id"`
	Token       string     `json:"token"`
	CreatedAt   time.Time  `json:"created_at"`
	AbandonedAt *time.Time `json:"abandoned_at"`
	Name        string     `json:"name"`
	Email       string     `json:"email"`
	Phone       string     `json:"phone"`
	CustomerID  *uuid.UUID `json:"customer_id"`
	Country     string     `json:"country"`
	Region      string     `json:"region"`
	Total       string     `json:"total"`
	Currency    string     `json:"currency"`
	ItemCount   int64      `json:"item_count"`
	Recovered   bool       `json:"recovered"`
	// RecoveryURL takes the buyer back to their checkout (Sooquna's link to
	// send or copy; the recovery email comes with marketing, 27).
	RecoveryURL string `json:"recovery_url"`
	// Reminders (marketing, 27): how many went out, the last, a click.
	RecoverySteps   int        `json:"recovery_steps"`
	RecoverySentAt  *time.Time `json:"recovery_sent_at"`
	RecoveryClicked *time.Time `json:"recovery_clicked_at"`
}

type AbandonedDetail struct {
	AbandonedSummary
	ShippingAddress *address.Address `json:"shipping_address"`
	Pricing         *Breakdown       `json:"pricing"`
	MarketingEmail  bool             `json:"marketing_email"`
	Locale          string           `json:"locale"`
	LastActivityAt  time.Time        `json:"last_activity_at"`
}

const abandonedCols = `id, token, created_at, abandoned_at, coalesce(email, ''), coalesce(phone, ''), customer_id, shipping_address,
	total, currency, recovered_at IS NOT NULL, pricing, marketing_email, locale, last_activity_at, recovery_step, recovery_sent_at, recovery_clicked_at`

func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

func (s *Service) scanAbandoned(ctx context.Context, r pgx.CollectableRow) (AbandonedDetail, error) {
	var d AbandonedDetail
	var ship, pricing []byte
	var total int64
	err := r.Scan(&d.ID, &d.Token, &d.CreatedAt, &d.AbandonedAt, &d.Email, &d.Phone, &d.CustomerID, &ship, &total, &d.Currency,
		&d.Recovered, &pricing, &d.MarketingEmail, &d.Locale, &d.LastActivityAt, &d.RecoverySteps, &d.RecoverySentAt, &d.RecoveryClicked)
	if err != nil {
		return d, err
	}
	if len(ship) > 0 {
		var a address.Address
		if json.Unmarshal(ship, &a) == nil {
			d.ShippingAddress = &a
			d.Name = strings.TrimSpace(a.FirstName + " " + a.LastName)
			d.Country, d.Region = a.CountryCode, a.ProvinceCode
			if d.Region == "" {
				d.Region = a.City
			}
		}
	}
	if len(pricing) > 0 {
		var b Breakdown
		if json.Unmarshal(pricing, &b) == nil {
			d.Pricing = &b
			d.ItemCount = b.ItemCount
		}
	}
	d.Total = decimal(total, d.Currency)
	d.RecoveryURL = s.links(ctx).CheckoutRecovery(d.Token)
	return d, nil
}

type abandonedCursor struct {
	At time.Time `json:"a"`
	ID uuid.UUID `json:"i"`
}

// Abandoned lists checkouts left with contact details (Sooquna: Orders >
// Abandoned checkouts), newest first.
func (s *Service) Abandoned(ctx context.Context, q string, limit int, after string) ([]AbandonedSummary, string, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var cur *abandonedCursor
	if after != "" {
		raw, err := base64.RawURLEncoding.DecodeString(after)
		var c abandonedCursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, "", errs.Invalid("invalid_cursor", "Invalid page cursor.")
		}
		cur = &c
	}
	out := []AbandonedSummary{}
	var next string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		args := []any{limit + 1}
		where := "abandoned_at IS NOT NULL"
		if q = strings.TrimSpace(q); q != "" {
			args = append(args, "%"+strings.ToLower(q)+"%")
			where += " AND (lower(coalesce(email, '')) LIKE $2 OR coalesce(phone, '') LIKE $2 OR lower(coalesce(shipping_address->>'last_name', '')) LIKE $2)"
		}
		if cur != nil {
			args = append(args, cur.At, cur.ID)
			n := len(args)
			where += " AND (abandoned_at, id) < ($" + strconv.Itoa(n-1) + ", $" + strconv.Itoa(n) + ")"
		}
		rows, err := tx.Query(ctx, `SELECT `+abandonedCols+` FROM checkouts WHERE `+where+` ORDER BY abandoned_at DESC, id DESC LIMIT $1`, args...)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AbandonedDetail, error) { return s.scanAbandoned(ctx, r) })
		if err != nil {
			return err
		}
		if len(list) > limit {
			list = list[:limit]
			last := list[limit-1]
			raw, _ := json.Marshal(abandonedCursor{At: *last.AbandonedAt, ID: last.ID})
			next = base64.RawURLEncoding.EncodeToString(raw)
		}
		for _, d := range list {
			out = append(out, d.AbandonedSummary)
		}
		return nil
	})
	return out, next, err
}

func (s *Service) AbandonedOne(ctx context.Context, id uuid.UUID) (AbandonedDetail, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return AbandonedDetail{}, err
	}
	var out AbandonedDetail
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+abandonedCols+` FROM checkouts WHERE id = $1 AND abandoned_at IS NOT NULL`, id)
		if err != nil {
			return err
		}
		out, err = pgx.CollectExactlyOneRow(rows, func(r pgx.CollectableRow) (AbandonedDetail, error) { return s.scanAbandoned(ctx, r) })
		if noRows(err) {
			return errs.NotFound("checkout_not_found", "Abandoned checkout not found.")
		}
		return err
	})
	return out, err
}

func (s *Service) httpAbandoned(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, next, err := s.Abandoned(r.Context(), r.URL.Query().Get("q"), limit, r.URL.Query().Get("after"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list, "page_info": map[string]any{"has_next_page": next != "", "end_cursor": next}})
}

func (s *Service) httpAbandonedOne(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("checkout_not_found", "Abandoned checkout not found."))
		return
	}
	out, err := s.AbandonedOne(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- jobs ----------

// SweepArgs flags abandoned checkouts (open, with contact, idle for an
// hour), expires old ones and deletes expired carts.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "checkout.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Pool *pgxpool.Pool // sooquna_platform: across stores
	Log  *slog.Logger
}

const AbandonAfter = time.Hour

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	if _, err := w.Pool.Exec(ctx, `UPDATE checkouts SET abandoned_at = now()
		WHERE status = 'open' AND abandoned_at IS NULL AND last_activity_at < now() - $1::interval
		  AND (email IS NOT NULL OR phone IS NOT NULL) AND line_items <> '[]'::jsonb`, AbandonAfter.String()); err != nil {
		return err
	}
	if _, err := w.Pool.Exec(ctx, `UPDATE checkouts SET status = 'expired' WHERE status = 'open' AND expires_at < now()`); err != nil {
		return err
	}
	_, err := w.Pool.Exec(ctx, `DELETE FROM carts WHERE expires_at < now() - interval '1 day'`)
	return err
}

func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
