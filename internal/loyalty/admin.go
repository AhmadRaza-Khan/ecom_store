package loyalty

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// Member is an account with its customer, for lists.
type Member struct {
	Account
	Name  string `json:"name"`
	Email string `json:"email"`
}

// CustomerLoyalty is a customer's card in the admin.
type CustomerLoyalty struct {
	Enabled      bool          `json:"enabled"`
	Account      *Account      `json:"account"`
	TierName     string        `json:"tier_name"`
	Transactions []Transaction `json:"transactions"`
	Codes        []Redeemed    `json:"codes"`
	Referred     int           `json:"referred"`
	Rewards      []Reward      `json:"rewards"` // what staff can redeem for them
}

func (s *Service) CustomerCard(ctx context.Context, customer uuid.UUID) (CustomerLoyalty, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return CustomerLoyalty{}, err
	}
	out := CustomerLoyalty{Transactions: []Transaction{}, Codes: []Redeemed{}, Rewards: []Reward{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		out.Enabled = p.Enabled
		a, err := accountIn(ctx, tx, customer, false)
		if errors.Is(err, ErrNoAccount) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Account = &a
		if t, ok := p.tierOf(a.Tier); ok {
			out.TierName = t.Name
		}
		out.Rewards = append(out.Rewards, p.available(a)...)
		if out.Transactions, err = transactionsIn(ctx, tx, customer, 100); err != nil {
			return err
		}
		if out.Codes, err = s.redeemedIn(ctx, tx, customer); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT count(*) FROM referrals WHERE referrer_customer_id = $1 AND status = 'rewarded'`, customer).Scan(&out.Referred)
	})
	return out, err
}

// Adjust adds or removes points by hand (with a note).
func (s *Service) Adjust(ctx context.Context, customer uuid.UUID, points int64, note string) (CustomerLoyalty, error) {
	if err := authz.Require(ctx, authz.LoyaltyManage); err != nil {
		return CustomerLoyalty{}, err
	}
	note = strings.TrimSpace(note)
	if points == 0 || points > 10_000_000 || points < -10_000_000 {
		return CustomerLoyalty{}, errs.Invalid("invalid_points", "Enter the points to add (or a negative number to remove).",
			errs.FieldError{Field: "points", Code: "invalid", Message: "Enter the points to add (or a negative number to remove)."})
	}
	if note == "" || utf8.RuneCountInString(note) > 500 {
		return CustomerLoyalty{}, errs.Invalid("note_required", "Say why (500 characters at most).",
			errs.FieldError{Field: "note", Code: "required", Message: "Say why (500 characters at most)."})
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND deleted_at IS NULL)`, customer).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errs.NotFound("customer_not_found", "Customer not found.")
		}
		if _, err := s.ensureAccount(ctx, tx, customer); err != nil {
			return err
		}
		if _, err := s.post(ctx, tx, Txn{CustomerID: customer, Kind: "adjust", Bucket: "available", Points: points, Source: "manual", Note: note,
			Actor: audit.ActorFrom(ctx).Name}); err != nil {
			return err
		}
		if err := s.updateTier(ctx, tx, customer, false); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "loyalty.points_adjusted", ResourceType: "customer", ResourceID: customer.String(),
			Metadata: map[string]any{"points": points, "note": note}})
	})
	if err != nil {
		return CustomerLoyalty{}, err
	}
	return s.CustomerCard(ctx, customer)
}

// RedeemFor redeems a reward for a customer (staff: at the counter or on
// the phone) and returns the code.
func (s *Service) RedeemFor(ctx context.Context, customer uuid.UUID, rewardID string) (string, error) {
	if err := authz.Require(ctx, authz.LoyaltyManage); err != nil {
		return "", err
	}
	var code string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if code, err = s.redeem(ctx, tx, customer, rewardID, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "loyalty.reward_redeemed", ResourceType: "customer", ResourceID: customer.String(),
			Metadata: map[string]any{"reward": rewardID}})
	})
	return code, err
}

// Members lists accounts (most points first, or a tier).
func (s *Service) Members(ctx context.Context, tier, q string, limit int) ([]Member, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	var out []Member
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT a.customer_id, a.points_available, a.points_pending, a.lifetime_points, a.tier, a.tier_since, a.tier_expires_at,
			a.referral_code, a.joined_at, a.last_activity_at, a.created_at, trim(c.first_name || ' ' || c.last_name), coalesce(c.email::text, '')
			FROM loyalty_accounts a JOIN customers c ON c.store_id = a.store_id AND c.id = a.customer_id
			WHERE c.deleted_at IS NULL AND ($1 = '' OR a.tier = $1)
			  AND ($2 = '' OR c.email::text ILIKE '%' || $2 || '%' OR (c.first_name || ' ' || c.last_name) ILIKE '%' || $2 || '%')
			ORDER BY a.points_available DESC, a.created_at LIMIT $3`, tier, q, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Member, error) {
			var m Member
			return m, r.Scan(&m.CustomerID, &m.Available, &m.Pending, &m.Lifetime, &m.Tier, &m.TierSince, &m.TierExpiresAt, &m.ReferralCode,
				&m.JoinedAt, &m.LastActivityAt, &m.CreatedAt, &m.Name, &m.Email)
		})
		return err
	})
	if out == nil {
		out = []Member{}
	}
	return out, err
}

// Overview is the program at a glance.
type Overview struct {
	Members        int64            `json:"members"`
	Available      int64            `json:"points_available"`
	Pending        int64            `json:"points_pending"`
	Liability      int64            `json:"liability"` // available points x a point's value (minor units)
	Currency       string           `json:"currency"`
	Earned30       int64            `json:"earned_30d"`
	Redeemed30     int64            `json:"redeemed_30d"`
	Redemptions30  int64            `json:"redemptions_30d"`
	ByTier         map[string]int64 `json:"by_tier"`
	ReferralStatus map[string]int64 `json:"referrals"`
}

func (s *Service) Overview(ctx context.Context) (Overview, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return Overview{}, err
	}
	out := Overview{Currency: current(ctx).Currency, ByTier: map[string]int64{}, ReferralStatus: map[string]int64{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(sum(points_available), 0), coalesce(sum(points_pending), 0) FROM loyalty_accounts`).
			Scan(&out.Members, &out.Available, &out.Pending); err != nil {
			return err
		}
		out.Liability = int64(float64(max(out.Available, 0)) * p.pointValue(out.Currency))
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(points) FILTER (WHERE bucket = 'available' AND points > 0 AND kind IN ('earn', 'release', 'adjust')), 0),
			coalesce(-sum(points) FILTER (WHERE kind = 'redeem'), 0), count(*) FILTER (WHERE kind = 'redeem')
			FROM loyalty_transactions WHERE created_at > now() - interval '30 days'`).Scan(&out.Earned30, &out.Redeemed30, &out.Redemptions30); err != nil {
			return err
		}
		for _, q := range []struct {
			sql string
			m   map[string]int64
		}{{`SELECT tier, count(*) FROM loyalty_accounts GROUP BY tier`, out.ByTier}, {`SELECT status, count(*) FROM referrals GROUP BY status`, out.ReferralStatus}} {
			rows, err := tx.Query(ctx, q.sql)
			if err != nil {
				return err
			}
			for rows.Next() {
				var k string
				var n int64
				if err := rows.Scan(&k, &n); err != nil {
					rows.Close()
					return err
				}
				q.m[k] = n
			}
			rows.Close()
		}
		return nil
	})
	return out, err
}

// ---------- routes ----------

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func idOf(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

// StoreRoutes: the program, members, a customer's points, referrals.
func (s *Service) StoreRoutes(rt *authz.Router) {
	manage := authz.Decl{Permission: authz.LoyaltyManage}
	view := authz.Decl{Permission: authz.CustomersView, NoAudit: true, Why: "read-only"}
	rt.Get("/loyalty/program", authz.Decl{Permission: authz.CustomersView, NoAudit: true, Why: "read-only"}, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Program(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Put("/loyalty/program", manage, func(w http.ResponseWriter, r *http.Request) {
		var in Program
		if err := httpx.DecodeJSON(w, r, &in, 256<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.SaveProgram(r.Context(), in)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Get("/loyalty/overview", view, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Overview(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Get("/loyalty/members", view, func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, err := s.Members(r.Context(), r.URL.Query().Get("tier"), r.URL.Query().Get("q"), limit)
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/customers/{id}/loyalty", view, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.CustomerCard(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/customers/{id}/loyalty/adjust", manage, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in struct {
			Points int64  `json:"points"`
			Note   string `json:"note"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Adjust(r.Context(), id, in.Points, in.Note)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/customers/{id}/loyalty/redeem", manage, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in struct {
			RewardID string `json:"reward_id"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		code, err := s.RedeemFor(r.Context(), id, in.RewardID)
		respond(w, r, http.StatusCreated, map[string]any{"code": code}, err)
	})
	rt.Get("/loyalty/referrals", authz.Decl{Permission: authz.LoyaltyManage, NoAudit: true, Why: "read-only"}, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Referrals(r.Context(), r.URL.Query().Get("status"))
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	for _, a := range []string{"approve", "reject"} {
		approve := a == "approve"
		rt.Post("/loyalty/referrals/{id}/"+a, manage, func(w http.ResponseWriter, r *http.Request) {
			id, err := idOf(r)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			respond(w, r, 0, nil, s.ReviewReferral(r.Context(), id, approve))
		})
	}
}
