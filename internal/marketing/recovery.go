package marketing

// Abandoned checkout recovery (27 §1): up to three reminders after the
// buyer leaves a checkout with contact details (default 1h, 24h, 72h after
// their last activity), an optional single-use discount code that expires
// in 48 hours, WhatsApp when the store has it on and the buyer opted in,
// and a manual "send reminder" from the admin. The link restores the exact
// checkout; a completed checkout whose reminder was clicked is a recovered
// sale (26 reports).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

const (
	maxRecoverySteps = 3
	recoveryCodeTTL  = 48 * time.Hour
	// recoveryWindow: checkouts idle longer than this get no more reminders.
	recoveryWindow = 30 * 24 * time.Hour
)

var errRecentlySent = errs.Conflict("recently_sent", "A reminder went out a few minutes ago. Try again later.")

type abandoned struct {
	ID            uuid.UUID
	Token         string
	Email, Phone  string
	CustomerID    *uuid.UUID
	Locale        string
	Step          int
	MarketingMail bool
	MarketingSMS  bool
	Pricing       []byte
	Currency      string
	FirstName     string
	LastActivity  time.Time
	EmailState    string
	SMSState      string
	Code          string
	OrderedSince  bool
}

const abandonedSelect = `SELECT c.id, c.token, coalesce(c.email, ''), coalesce(c.phone, ''), c.customer_id, c.locale, c.recovery_step,
	c.marketing_email, c.marketing_sms, c.pricing, c.currency,
	coalesce(nullif(c.shipping_address->>'first_name', ''), cu.first_name, ''), c.last_activity_at,
	coalesce(cu.email_marketing_state, ''), coalesce(cu.sms_marketing_state, ''),
	coalesce((SELECT dc.code FROM discount_codes dc WHERE dc.store_id = c.store_id AND dc.code = c.recovery_code AND dc.expires_at > now()
	  AND coalesce(dc.max_uses > dc.usage_count, true)), ''),
	EXISTS (SELECT 1 FROM orders o WHERE o.store_id = c.store_id AND o.created_at > c.created_at AND o.cancelled_at IS NULL
	  AND ((c.email IS NOT NULL AND o.email = c.email) OR (c.customer_id IS NOT NULL AND o.customer_id = c.customer_id)))
	FROM checkouts c LEFT JOIN customers cu ON cu.store_id = c.store_id AND cu.id = c.customer_id`

func scanAbandoned(r pgx.CollectableRow) (abandoned, error) {
	var a abandoned
	err := r.Scan(&a.ID, &a.Token, &a.Email, &a.Phone, &a.CustomerID, &a.Locale, &a.Step, &a.MarketingMail, &a.MarketingSMS, &a.Pricing,
		&a.Currency, &a.FirstName, &a.LastActivity, &a.EmailState, &a.SMSState, &a.Code, &a.OrderedSince)
	return a, err
}

// recoveryDelays are the steps that are on, in hours after last activity.
func recoveryDelays(set features.Set) []int64 {
	var out []int64
	last := int64(0)
	for _, k := range []string{"step1_hours", "step2_hours", "step3_hours"} {
		h := set.Int(features.AbandonedCart, k)
		if h <= 0 || h <= last {
			continue
		}
		out = append(out, h)
		last = h
	}
	return out
}

// emailConsent: may this buyer get the reminder by email?
func (a abandoned) emailConsent(audience string) bool {
	if a.Email == "" || a.EmailState == "unsubscribed" {
		return false
	}
	return audience != "subscribed" || a.MarketingMail || a.EmailState == "subscribed"
}

// whatsAppConsent: WhatsApp marketing templates need the buyer's opt-in.
func (a abandoned) whatsAppConsent() bool {
	return a.Phone != "" && a.SMSState != "unsubscribed" && (a.MarketingSMS || a.SMSState == "subscribed")
}

// sweepRecovery sends the reminders that are due in one store.
func (s *Service) sweepRecovery(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		set := s.set(ctx, tx)
		if !set.On(features.AbandonedCart) {
			return nil
		}
		delays := recoveryDelays(set)
		rows, err := tx.Query(ctx, abandonedSelect+`
			WHERE c.status = 'open' AND c.abandoned_at IS NOT NULL AND c.recovered_at IS NULL AND c.recovery_step < $1
			  AND c.last_activity_at > now() - $2::interval
			ORDER BY c.abandoned_at LIMIT 500 FOR UPDATE OF c SKIP LOCKED`, maxRecoverySteps, recoveryWindow.String())
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanAbandoned)
		if err != nil {
			return err
		}
		now := s.now()
		for _, a := range list {
			if a.OrderedSince || a.Step >= len(delays) {
				// bought since, or no more steps: stop reminding
				if _, err := tx.Exec(ctx, `UPDATE checkouts SET recovery_step = $2 WHERE id = $1`, a.ID, maxRecoverySteps); err != nil {
					return err
				}
				continue
			}
			if a.LastActivity.Add(time.Duration(delays[a.Step]) * time.Hour).After(now) {
				continue
			}
			if err := s.remind(ctx, tx, set, a, a.Step+1, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// remind sends step (1-based) to the buyer and records it.
func (s *Service) remind(ctx context.Context, tx db.TenantTx, set features.Set, a abandoned, step int, manual bool) error {
	audience := set.String(features.AbandonedCart, "audience")
	email := ""
	if a.emailConsent(audience) || (manual && a.Email != "" && a.EmailState != "unsubscribed") {
		email = a.Email
	}
	phone := ""
	if a.whatsAppConsent() {
		phone = a.Phone
	}
	code := a.Code
	if pct := int(set.Int(features.AbandonedCart, "discount_percent")); code == "" && pct > 0 && step >= int(set.Int(features.AbandonedCart, "discount_step")) &&
		(email != "" || phone != "") {
		c, err := s.discounts.IssueCode(ctx, tx, "abandoned_recovery_"+strconv.Itoa(pct), fmt.Sprintf("Abandoned checkout recovery (%d%%)", pct), pct,
			recoveryCodeTTL, "BACK")
		if err != nil {
			return err
		}
		code = c
	}
	if _, err := tx.Exec(ctx, `UPDATE checkouts SET recovery_step = greatest(recovery_step, $2), recovery_sent_at = now(),
		recovery_code = coalesce(nullif($3, ''), recovery_code) WHERE id = $1`, a.ID, step, code); err != nil {
		return err
	}
	if email == "" && phone == "" {
		return nil // no consent: the step counts as passed
	}
	q := url.Values{"recover": {strconv.Itoa(step)}}
	if code != "" {
		q.Set("discount", code)
	}
	path := "checkouts/" + a.Token + "?" + q.Encode()
	typ, vars := "abandoned_checkout", map[string]string{"name": a.FirstName}
	if code != "" {
		typ = "abandoned_checkout_discount"
		vars["code"] = code
		vars["percent"] = strconv.FormatInt(set.Int(features.AbandonedCart, "discount_percent"), 10)
	}
	event := "abandoned_checkout:" + a.ID.String() + ":" + strconv.Itoa(step)
	if manual {
		event += ":manual:" + strconv.FormatInt(s.now().Unix()/600, 10)
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: typ, To: email, Name: a.FirstName, Locale: a.Locale, EventID: event,
		RelatedType: "checkout", RelatedID: a.ID.String(), Vars: vars, Link: s.links(ctx).HostedURL("/" + path),
		Summary: recoverySummary(a), Phone: phone, ButtonPath: path})
}

// recoverySummary lists the cart in the email.
func recoverySummary(a abandoned) *notify.Summary {
	var b struct {
		Lines []struct {
			ProductTitle   string `json:"product_title"`
			VariantTitle   string `json:"variant_title"`
			Image          string `json:"image"`
			Quantity       int64  `json:"quantity"`
			FinalLinePrice int64  `json:"final_line_price"`
		} `json:"lines"`
		Subtotal int64 `json:"subtotal"`
	}
	if len(a.Pricing) == 0 || json.Unmarshal(a.Pricing, &b) != nil || len(b.Lines) == 0 {
		return nil
	}
	sum := &notify.Summary{}
	for _, l := range b.Lines {
		detail := l.VariantTitle
		if detail == "Default Title" {
			detail = ""
		}
		sum.Lines = append(sum.Lines, notify.SummaryLine{Title: l.ProductTitle, Detail: detail, Quantity: int(l.Quantity),
			Amount: display(l.FinalLinePrice, a.Currency), Image: l.Image})
	}
	sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Subtotal", Amount: display(b.Subtotal, a.Currency), Strong: true})
	return sum
}

// SendRecovery sends a reminder now (Abandoned checkouts › Send reminder).
func (s *Service) SendRecovery(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, abandonedSelect+` WHERE c.id = $1 AND c.abandoned_at IS NOT NULL AND c.status = 'open' FOR UPDATE OF c`, id)
		if err != nil {
			return err
		}
		a, err := pgx.CollectExactlyOneRow(rows, scanAbandoned)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("checkout_not_found", "Abandoned checkout not found.")
		}
		if err != nil {
			return err
		}
		var recent bool
		if err := tx.QueryRow(ctx, `SELECT coalesce(recovery_sent_at > now() - interval '10 minutes', false) FROM checkouts WHERE id = $1`, id).
			Scan(&recent); err != nil {
			return err
		}
		if recent {
			return errRecentlySent
		}
		if a.Email == "" || a.EmailState == "unsubscribed" {
			if !a.whatsAppConsent() {
				return errs.Conflict("no_contact", "This customer can't be emailed: there's no email address or they unsubscribed. Copy the link and send it yourself.")
			}
		}
		step := min(a.Step+1, maxRecoverySteps)
		if err := s.remind(ctx, tx, s.set(ctx, tx), a, step, true); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "checkout.recovery_sent", ResourceType: "checkout", ResourceID: id.String(),
			Metadata: map[string]any{"step": step}})
	})
}

// ---------- periodic work ----------

// SweepArgs runs the timed marketing work: abandoned checkout reminders,
// automation steps that are due, scheduled campaigns, daily triggers.
type SweepArgs struct{}

func (SweepArgs) Kind() string { return "marketing.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Marketing *Service
	Pool      *pgxpool.Pool // sooquna_platform: sees every store
}

func (w *SweepWorker) Timeout(*river.Job[SweepArgs]) time.Duration { return 10 * time.Minute }

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	s := w.Marketing
	stores := func(q string, args ...any) []uuid.UUID {
		rows, err := w.Pool.Query(ctx, q, args...)
		if err != nil {
			s.log.WarnContext(ctx, "marketing sweep", slog.Any("error", err))
			return nil
		}
		list, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return list
	}
	for _, id := range stores(`SELECT DISTINCT store_id FROM checkouts WHERE status = 'open' AND abandoned_at IS NOT NULL
		AND recovered_at IS NULL AND recovery_step < $1 AND last_activity_at > now() - $2::interval`, maxRecoverySteps, recoveryWindow.String()) {
		if err := s.sweepRecovery(ctx, id); err != nil {
			s.log.WarnContext(ctx, "abandoned recovery", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	s.sweepCampaigns(ctx, w.Pool)
	s.sweepFlows(ctx, w.Pool)
	return nil
}

// SweepJob runs every 5 minutes.
func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// ---------- reports ----------

func init() {
	analytics.RegisterReport(analytics.ReportDef{Key: "abandoned_recovery", Category: "marketing", Chart: "line", GroupBy: analytics.Periods(),
		Permission: authz.AnalyticsView, Columns: []analytics.Column{{Key: "period", Type: "date"}, {Key: "abandoned", Type: "int"},
			{Key: "reminded", Type: "int"}, {Key: "clicked", Type: "int"}, {Key: "recovered", Type: "int"}, {Key: "recovery_rate", Type: "percent"},
			{Key: "recovered_sales", Type: "money"}}},
		func(p analytics.Params) (string, []any) {
			b := analytics.Bucket(p.GroupBy, "(c.abandoned_at AT TIME ZONE $3)::date")
			return `SELECT ` + b + `, count(*), count(*) FILTER (WHERE c.recovery_sent_at IS NOT NULL),
				count(*) FILTER (WHERE c.recovery_clicked_at IS NOT NULL),
				count(*) FILTER (WHERE c.completed_order_id IS NOT NULL AND c.recovery_clicked_at IS NOT NULL),
				round(100.0 * count(*) FILTER (WHERE c.completed_order_id IS NOT NULL AND c.recovery_clicked_at IS NOT NULL)
				  / greatest(count(*) FILTER (WHERE c.recovery_sent_at IS NOT NULL), 1), 2),
				coalesce(sum(o.total) FILTER (WHERE c.recovery_clicked_at IS NOT NULL), 0)
				FROM checkouts c LEFT JOIN orders o ON o.store_id = c.store_id AND o.id = c.completed_order_id AND o.cancelled_at IS NULL
				WHERE c.abandoned_at IS NOT NULL AND (c.abandoned_at AT TIME ZONE $3)::date BETWEEN $1 AND $2
				GROUP BY 1 ORDER BY 1`, []any{p.Range.From, p.Range.To, p.TZ}
		})
}
