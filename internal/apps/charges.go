package apps

// App charges (specs-v2/43 §6, §8): an app asks the merchant to approve a
// recurring plan, a usage charge with a monthly cap, or a one-time charge.
// The merchant approves it in the admin (the charge's confirmation URL);
// what it costs is billed on the store's monthly apps bill, a Sooquna
// invoice (billing.IssueAppsBill). Recurring plans are billed in arrears by
// the day, so an uninstall (or a new plan) stops them at the day. When the
// bill is paid the developer earns their share (partner_earnings, source
// "app", paid out after the refund window like theme sales).

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

const (
	// pendingChargeTTL: a charge the merchant didn't answer expires.
	pendingChargeTTL  = 48 * time.Hour
	maxPendingCharges = 20
	// overdueGrace: a store with an apps bill this far past due can't
	// approve new charges until it pays.
	overdueGrace = 30 * 24 * time.Hour
	// AppRefundWindow: developers' shares are paid out after it.
	AppRefundWindow = 14 * 24 * time.Hour
	// AppFeeFreeMinor: a developer keeps all of their app revenue up to
	// this much (in the billing currency: QAR 3.64M, about USD 1M); past
	// it, their share is the listing's revenue_share_percent.
	AppFeeFreeMinor = int64(364_000_000)
	defaultShare    = 85.0
)

var (
	errChargeNotFound = errs.NotFound("charge_not_found", "That charge doesn't exist.")
	errCustomCharge   = errs.Forbidden("charges_partner_only", "Only partner apps charge merchants through Sooquna.")
	errChargeState    = errs.Conflict("charge_not_pending", "This charge was already answered.")
	errAppsOverdue    = errs.Conflict("apps_bill_overdue", "An apps bill is more than 30 days overdue. Pay it in Settings › Billing to approve new charges.")
	errCapReached     = errs.Invalid("usage_cap_reached", "This usage would go over the charge's monthly cap. Ask the merchant to approve a higher cap.")
)

// Charge is what an app charges a store.
type Charge struct {
	ID                uuid.UUID  `json:"id"`
	AppID             uuid.UUID  `json:"app_id"` // the store's app (installed apps)
	Kind              string     `json:"kind"`   // recurring | usage | one_time
	Name              string     `json:"name"`
	PriceMinor        int64      `json:"price_minor"`
	Currency          string     `json:"currency"`
	Interval          string     `json:"interval,omitempty"`
	CappedAmountMinor int64      `json:"capped_amount_minor,omitempty"`
	Terms             string     `json:"terms,omitempty"`
	TrialDays         int        `json:"trial_days"`
	Test              bool       `json:"test"`
	Status            string     `json:"status"` // pending | active | cancelled | declined | expired
	ConfirmationURL   string     `json:"confirmation_url,omitempty"`
	ReturnURL         string     `json:"return_url"`
	ActivatedAt       *time.Time `json:"activated_at,omitempty"`
	TrialEndsAt       *time.Time `json:"trial_ends_at,omitempty"`
	CancelledAt       *time.Time `json:"cancelled_at,omitempty"`
	BilledThrough     *time.Time `json:"billed_through,omitempty"`
	// Usage charges: what's been used this month (toward the cap).
	BalanceUsedMinor int64     `json:"balance_used_minor,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	token            string
}

const chargeCols = `c.id, c.app_id, c.kind, c.name, c.price_minor, c.currency, c."interval", c.capped_amount_minor, c.terms, c.trial_days, c.test, c.status,
	c.confirmation_url_token, c.return_url, c.activated_at, c.trial_ends_at, c.cancelled_at, c.billed_through, c.created_at,
	CASE WHEN c.kind = 'usage' THEN coalesce((SELECT sum(u.amount_minor) FROM app_usage_records u WHERE u.charge_id = c.id
	  AND u.created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'), 0) ELSE 0 END
	FROM app_charges c`

func scanCharge(r pgx.CollectableRow) (Charge, error) {
	var c Charge
	err := r.Scan(&c.ID, &c.AppID, &c.Kind, &c.Name, &c.PriceMinor, &c.Currency, &c.Interval, &c.CappedAmountMinor, &c.Terms, &c.TrialDays, &c.Test,
		&c.Status, &c.token, &c.ReturnURL, &c.ActivatedAt, &c.TrialEndsAt, &c.CancelledAt, &c.BilledThrough, &c.CreatedAt, &c.BalanceUsedMinor)
	return c, err
}

func (s *Service) confirmationURL(handle string, c Charge) string {
	return fmt.Sprintf("%s/store/%s/apps/charges/%s?token=%s", strings.TrimRight(s.cfg.AdminURL, "/"), handle, c.ID, url.QueryEscape(c.token))
}

func (s *Service) chargesIn(ctx context.Context, tx db.TenantTx, where string, args ...any) ([]Charge, error) {
	// nosemgrep: sql-string-concat -- chargeCols and where are this package's fixed fragments; values are $n parameters
	rows, err := tx.Query(ctx, `SELECT `+chargeCols+` `+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanCharge)
	if out == nil {
		out = []Charge{}
	}
	return out, err
}

func (s *Service) chargeIn(ctx context.Context, tx db.TenantTx, appID, id uuid.UUID) (Charge, error) {
	q := `WHERE c.id = $1`
	args := []any{id}
	if appID != uuid.Nil {
		q += ` AND c.app_id = $2`
		args = append(args, appID)
	}
	cs, err := s.chargesIn(ctx, tx, q, args...)
	if err != nil {
		return Charge{}, err
	}
	if len(cs) == 0 {
		return Charge{}, errChargeNotFound
	}
	return cs[0], nil
}

// billingCurrency is the store's Sooquna billing currency (its plan's).
func (s *Service) billingCurrency(ctx context.Context, storeID uuid.UUID) (string, error) {
	var cur string
	err := s.platform.QueryRow(ctx, `SELECT p.currency FROM subscriptions su JOIN plans p ON p.id = su.plan_id WHERE su.store_id = $1`, storeID).Scan(&cur)
	if errors.Is(err, pgx.ErrNoRows) {
		return "QAR", nil
	}
	return cur, err
}

// chargingApp is the calling app, which must be a partner app that's on.
func (s *Service) chargingApp(ctx context.Context, tx db.TenantTx) (uuid.UUID, uuid.UUID, error) {
	app := appOf(ctx)
	if app == nil {
		return uuid.Nil, uuid.Nil, errCustomCharge
	}
	var partner *uuid.UUID
	var status string
	if err := tx.QueryRow(ctx, `SELECT partner_app_id, status FROM apps WHERE id = $1`, *app).Scan(&partner, &status); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if partner == nil {
		return uuid.Nil, uuid.Nil, errCustomCharge
	}
	if status != "active" {
		return uuid.Nil, uuid.Nil, errUninstalled
	}
	var disabled bool
	if err := s.platform.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM partner_apps WHERE id = $1`, *partner).Scan(&disabled); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if disabled {
		return uuid.Nil, uuid.Nil, errAppDisabled
	}
	return *app, *partner, nil
}

// ChargeInput is what an app asks the merchant to approve.
type ChargeInput struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	PriceMinor        int64  `json:"price_minor"`
	Currency          string `json:"currency"`
	Interval          string `json:"interval"`
	TrialDays         int    `json:"trial_days"`
	CappedAmountMinor int64  `json:"capped_amount_minor"`
	Terms             string `json:"terms"`
	ReturnURL         string `json:"return_url"`
	Test              bool   `json:"test"`
}

func (in *ChargeInput) validate(currency string) error {
	in.Name, in.Terms = strings.TrimSpace(in.Name), strings.TrimSpace(in.Terms)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		return fieldErr("name", "required", "Name the charge (100 characters at most).")
	}
	if in.Currency == "" {
		in.Currency = currency
	}
	if !strings.EqualFold(in.Currency, currency) {
		return fieldErr("currency", "invalid", "This store is billed in "+currency+": charge in "+currency+".")
	}
	in.Currency = currency
	switch in.Kind {
	case "recurring":
		if in.Interval == "" {
			in.Interval = "month"
		}
		if in.Interval != "month" && in.Interval != "year" {
			return fieldErr("interval", "invalid", "A recurring charge is monthly or yearly.")
		}
		if in.PriceMinor <= 0 {
			return fieldErr("price_minor", "invalid", "Give the plan's price in minor units.")
		}
		in.CappedAmountMinor, in.Terms = 0, ""
	case "usage":
		if in.CappedAmountMinor <= 0 {
			return fieldErr("capped_amount_minor", "required", "Give the most usage can cost in a month.")
		}
		if in.Terms == "" || utf8.RuneCountInString(in.Terms) > 500 {
			return fieldErr("terms", "required", "Say what usage is charged for (500 characters at most).")
		}
		in.PriceMinor, in.Interval, in.TrialDays = 0, "", 0
	case "one_time":
		if in.PriceMinor <= 0 {
			return fieldErr("price_minor", "invalid", "Give the price in minor units.")
		}
		in.Interval, in.TrialDays, in.CappedAmountMinor, in.Terms = "", 0, 0, ""
	default:
		return fieldErr("kind", "invalid", "A charge is recurring, usage or one_time.")
	}
	if in.PriceMinor > 100_000_000 || in.CappedAmountMinor > 100_000_000 {
		return fieldErr("price_minor", "too_large", "That's more than an app can charge.")
	}
	if in.TrialDays < 0 || in.TrialDays > 365 {
		return fieldErr("trial_days", "invalid", "A trial is 0 to 365 days.")
	}
	u, err := url.Parse(strings.TrimSpace(in.ReturnURL))
	if err != nil || u.Scheme != "https" || u.Host == "" || len(in.ReturnURL) > 2048 {
		return fieldErr("return_url", "invalid", "Give the https address to send the merchant back to.")
	}
	in.ReturnURL = u.String()
	return nil
}

func chargeToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// CreateCharge: the calling app asks the merchant to approve a charge. The
// answer has the confirmation URL to send the merchant to. Development
// stores' charges are always test charges (never billed).
func (s *Service) CreateCharge(ctx context.Context, in ChargeInput) (Charge, error) {
	// Only partner apps charge (appOf is also the permission check: the
	// app's own token, scoped to this store).
	app := appOf(ctx)
	if app == nil {
		return Charge{}, errCustomCharge
	}
	sc := current(ctx)
	currency, err := s.billingCurrency(ctx, sc.ID)
	if err != nil {
		return Charge{}, err
	}
	if err := in.validate(currency); err != nil {
		return Charge{}, err
	}
	if sc.Development {
		in.Test = true
	}
	var c Charge
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		app, _, err := s.chargingApp(ctx, tx)
		if err != nil {
			return err
		}
		var pending int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_charges WHERE app_id = $1 AND status = 'pending'`, app).Scan(&pending); err != nil {
			return err
		}
		if pending >= maxPendingCharges {
			return errs.RateLimited("too_many_pending_charges", "This app has 20 charges waiting for the merchant.", time.Hour)
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO app_charges (store_id, id, app_id, kind, name, price_minor, currency, "interval", capped_amount_minor, terms,
			trial_days, test, confirmation_url_token, return_url) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			tx.StoreID(), id, app, in.Kind, in.Name, in.PriceMinor, in.Currency, in.Interval, in.CappedAmountMinor, in.Terms, in.TrialDays, in.Test,
			chargeToken(), in.ReturnURL); err != nil {
			return err
		}
		if c, err = s.chargeIn(ctx, tx, app, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "app.charge_requested", ResourceType: "app_charge", ResourceID: id.String(),
			Metadata: map[string]any{"kind": in.Kind, "price_minor": in.PriceMinor, "capped_amount_minor": in.CappedAmountMinor, "test": in.Test}})
	})
	if err != nil {
		return Charge{}, err
	}
	c.ConfirmationURL = s.confirmationURL(sc.Handle, c)
	return c, nil
}

// AppCharges lists the calling app's charges in the store.
func (s *Service) AppCharges(ctx context.Context) ([]Charge, error) {
	app := appOf(ctx)
	if app == nil {
		return nil, errCustomCharge
	}
	var out []Charge
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.chargesIn(ctx, tx, `WHERE c.app_id = $1 ORDER BY c.created_at DESC LIMIT 250`, *app)
		return err
	})
	sc := current(ctx)
	for i := range out {
		if out[i].Status == "pending" {
			out[i].ConfirmationURL = s.confirmationURL(sc.Handle, out[i])
		}
	}
	return out, err
}

// AppCharge is one of the calling app's charges.
func (s *Service) AppCharge(ctx context.Context, id uuid.UUID) (Charge, error) {
	app := appOf(ctx)
	if app == nil {
		return Charge{}, errCustomCharge
	}
	var c Charge
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		c, err = s.chargeIn(ctx, tx, *app, id)
		return err
	})
	if err == nil && c.Status == "pending" {
		c.ConfirmationURL = s.confirmationURL(current(ctx).Handle, c)
	}
	return c, err
}

// CancelCharge: the calling app ends one of its charges (a plan stops at
// the day; a pending one can no longer be approved).
func (s *Service) CancelCharge(ctx context.Context, id uuid.UUID) (Charge, error) {
	app := appOf(ctx)
	if app == nil {
		return Charge{}, errCustomCharge
	}
	var c Charge
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = s.chargeIn(ctx, tx, *app, id); err != nil {
			return err
		}
		switch c.Status {
		case "pending":
			_, err = tx.Exec(ctx, `UPDATE app_charges SET status = 'expired', version = version + 1 WHERE id = $1`, id)
		case "active":
			if c.Kind == "one_time" {
				return errs.Conflict("charge_one_time", "A one-time charge can't be cancelled once approved.")
			}
			_, err = tx.Exec(ctx, `UPDATE app_charges SET status = 'cancelled', cancelled_at = now(), version = version + 1 WHERE id = $1`, id)
		default:
			return errChargeState
		}
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "app.charge_cancelled", ResourceType: "app_charge", ResourceID: id.String()}); err != nil {
			return err
		}
		c, err = s.chargeIn(ctx, tx, *app, id)
		return err
	})
	return c, err
}

// UsageRecord is one usage charge.
type UsageRecord struct {
	ID             uuid.UUID `json:"id"`
	ChargeID       uuid.UUID `json:"charge_id"`
	Description    string    `json:"description"`
	AmountMinor    int64     `json:"amount_minor"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	Billed         bool      `json:"billed"`
	CreatedAt      time.Time `json:"created_at"`
}

type UsageInput struct {
	Description    string `json:"description"`
	AmountMinor    int64  `json:"amount_minor"`
	IdempotencyKey string `json:"idempotency_key"`
}

const (
	usageFields = `id, charge_id, description, amount_minor, idempotency_key, billed_invoice_id IS NOT NULL, created_at`
	usageCols   = usageFields + ` FROM app_usage_records`
)

func scanUsage(r pgx.CollectableRow) (UsageRecord, error) {
	var u UsageRecord
	err := r.Scan(&u.ID, &u.ChargeID, &u.Description, &u.AmountMinor, &u.IdempotencyKey, &u.Billed, &u.CreatedAt)
	return u, err
}

// CreateUsage records usage on the calling app's active usage charge. The
// same idempotency_key returns the first record. Usage past the charge's
// monthly cap is refused.
func (s *Service) CreateUsage(ctx context.Context, chargeID uuid.UUID, in UsageInput) (UsageRecord, bool, error) {
	app := appOf(ctx)
	if app == nil {
		return UsageRecord{}, false, errCustomCharge
	}
	in.Description, in.IdempotencyKey = strings.TrimSpace(in.Description), strings.TrimSpace(in.IdempotencyKey)
	if in.Description == "" || utf8.RuneCountInString(in.Description) > 255 {
		return UsageRecord{}, false, fieldErr("description", "required", "Describe the usage (255 characters at most).")
	}
	if in.AmountMinor <= 0 {
		return UsageRecord{}, false, fieldErr("amount_minor", "invalid", "Give the amount in minor units.")
	}
	if len(in.IdempotencyKey) > 100 {
		return UsageRecord{}, false, fieldErr("idempotency_key", "too_long", "Keep the idempotency key to 100 characters.")
	}
	var out UsageRecord
	created := false
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if in.IdempotencyKey != "" {
			rows, err := tx.Query(ctx, `SELECT `+usageCols+` WHERE charge_id = $1 AND idempotency_key = $2`, chargeID, in.IdempotencyKey)
			if err != nil {
				return err
			}
			got, err := pgx.CollectRows(rows, scanUsage)
			if err != nil {
				return err
			}
			if len(got) == 1 {
				out = got[0]
				return nil
			}
		}
		var kind, status string
		var cap int64
		err := tx.QueryRow(ctx, `SELECT kind, status, capped_amount_minor FROM app_charges WHERE id = $1 AND app_id = $2 FOR UPDATE`, chargeID, *app).
			Scan(&kind, &status, &cap)
		if errors.Is(err, pgx.ErrNoRows) {
			return errChargeNotFound
		}
		if err != nil {
			return err
		}
		if kind != "usage" || status != "active" {
			return errs.Conflict("charge_not_usage", "Record usage on an active usage charge.")
		}
		var used int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount_minor), 0) FROM app_usage_records WHERE charge_id = $1
			AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, chargeID).Scan(&used); err != nil {
			return err
		}
		if used+in.AmountMinor > cap {
			return errCapReached
		}
		rows, err := tx.Query(ctx, `INSERT INTO app_usage_records (store_id, id, charge_id, description, amount_minor, idempotency_key)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+usageFields, tx.StoreID(), ids.New(), chargeID, in.Description,
			in.AmountMinor, in.IdempotencyKey)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectExactlyOneRow(rows, scanUsage); err != nil {
			return err
		}
		created = true
		return nil
	})
	return out, created, err
}

// UsageRecords lists a charge's usage (the calling app's).
func (s *Service) UsageRecords(ctx context.Context, chargeID uuid.UUID) ([]UsageRecord, error) {
	app := appOf(ctx)
	if app == nil {
		return nil, errCustomCharge
	}
	var out []UsageRecord
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.chargeIn(ctx, tx, *app, chargeID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+usageCols+` WHERE charge_id = $1 ORDER BY created_at DESC LIMIT 1000`, chargeID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanUsage)
		return err
	})
	if out == nil {
		out = []UsageRecord{}
	}
	return out, err
}

// ---------- the merchant ----------

// ChargeApproval is a charge as the merchant sees it before answering.
type ChargeApproval struct {
	Charge
	AppName   string `json:"app_name"`
	Developer string `json:"developer"`
	Listing   string `json:"listing,omitempty"` // the App Store handle, when public
	// Replaces: the plan an approved recurring charge ends.
	Replaces *Charge `json:"replaces,omitempty"`
	// TrialUsed: the store had a trial of this app before (no new one).
	TrialUsed bool `json:"trial_used"`
}

func (s *Service) approval(ctx context.Context, tx db.TenantTx, c Charge) (ChargeApproval, error) {
	out := ChargeApproval{Charge: c}
	var partner *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT name, partner_app_id FROM apps WHERE id = $1`, c.AppID).Scan(&out.AppName, &partner); err != nil {
		return out, err
	}
	if partner != nil {
		if err := s.platform.QueryRow(ctx, `SELECT coalesce(o.name, ''), CASE WHEN p.distribution = 'public' THEN p.handle ELSE '' END
			FROM partner_apps p LEFT JOIN organizations o ON o.id = p.org_id WHERE p.id = $1`, *partner).Scan(&out.Developer, &out.Listing); err != nil {
			return out, err
		}
	}
	if c.Kind == "recurring" {
		prev, err := s.chargesIn(ctx, tx, `WHERE c.app_id = $1 AND c.kind = 'recurring' AND c.status = 'active' AND c.id <> $2`, c.AppID, c.ID)
		if err != nil {
			return out, err
		}
		if len(prev) > 0 {
			out.Replaces = &prev[0]
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_charges WHERE app_id = $1 AND kind = 'recurring' AND trial_ends_at IS NOT NULL AND id <> $2)`,
			c.AppID, c.ID).Scan(&out.TrialUsed); err != nil {
			return out, err
		}
	}
	return out, nil
}

// ChargeForApproval shows a charge to the merchant (the confirmation URL's
// token must match).
func (s *Service) ChargeForApproval(ctx context.Context, id uuid.UUID, token string) (ChargeApproval, error) {
	if err := authz.Require(ctx, authz.BillingView); err != nil {
		return ChargeApproval{}, err
	}
	var out ChargeApproval
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.chargeIn(ctx, tx, uuid.Nil, id)
		if err != nil {
			return err
		}
		if !tokenEqual(c.token, token) {
			return errChargeNotFound
		}
		out, err = s.approval(ctx, tx, c)
		return err
	})
	return out, err
}

func tokenEqual(a, b string) bool {
	return len(a) > 0 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// SetChargeDecision approves or declines a pending charge. Approving a plan
// ends the app's current plan at the day. It answers with where to send
// the merchant (the app's return_url with ?charge_id=).
func (s *Service) SetChargeDecision(ctx context.Context, id uuid.UUID, token string, approve bool) (Charge, string, error) {
	if err := authz.Require(ctx, authz.BillingManage); err != nil {
		return Charge{}, "", err
	}
	sc := current(ctx)
	if approve && s.bill != nil {
		n, err := s.bill.OverdueAppsBills(ctx, sc.ID, overdueGrace)
		if err != nil {
			return Charge{}, "", err
		}
		if n > 0 {
			return Charge{}, "", errAppsOverdue
		}
	}
	var c Charge
	user := actorUser(ctx)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = s.chargeIn(ctx, tx, uuid.Nil, id); err != nil {
			return err
		}
		if !tokenEqual(c.token, token) {
			return errChargeNotFound
		}
		if c.Status != "pending" {
			return errChargeState
		}
		var appStatus string
		if err := tx.QueryRow(ctx, `SELECT status FROM apps WHERE id = $1 FOR UPDATE`, c.AppID).Scan(&appStatus); err != nil {
			return err
		}
		if appStatus != "active" {
			return errUninstalled
		}
		now := s.now()
		if !approve {
			if _, err := tx.Exec(ctx, `UPDATE app_charges SET status = 'declined', decided_by = $2, version = version + 1 WHERE id = $1`, id, user); err != nil {
				return err
			}
		} else {
			a, err := s.approval(ctx, tx, c)
			if err != nil {
				return err
			}
			if a.Replaces != nil {
				if _, err := tx.Exec(ctx, `UPDATE app_charges SET status = 'cancelled', cancelled_at = $2, version = version + 1 WHERE id = $1`,
					a.Replaces.ID, now); err != nil {
					return err
				}
			}
			var trialEnds *time.Time
			if c.Kind == "recurring" && c.TrialDays > 0 && !a.TrialUsed {
				t := now.AddDate(0, 0, c.TrialDays)
				trialEnds = &t
			}
			if _, err := tx.Exec(ctx, `UPDATE app_charges SET status = 'active', activated_at = $2, trial_ends_at = $3, decided_by = $4, version = version + 1
				WHERE id = $1`, id, now, trialEnds, user); err != nil {
				return err
			}
		}
		action := "app.charge_declined"
		if approve {
			action = "app.charge_approved"
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "app_charge", ResourceID: id.String(),
			Metadata: map[string]any{"kind": c.Kind, "name": c.Name, "price_minor": c.PriceMinor, "capped_amount_minor": c.CappedAmountMinor}}); err != nil {
			return err
		}
		c, err = s.chargeIn(ctx, tx, uuid.Nil, id)
		return err
	})
	if err != nil {
		return Charge{}, "", err
	}
	back := c.ReturnURL
	if u, err := url.Parse(back); err == nil {
		q := u.Query()
		q.Set("charge_id", c.ID.String())
		u.RawQuery = q.Encode()
		back = u.String()
	}
	return c, back, nil
}

// InstalledAppCharges lists an installed app's charges (Installed apps ›
// the app's billing).
func (s *Service) InstalledAppCharges(ctx context.Context, appID uuid.UUID) ([]Charge, error) {
	if err := authz.Require(ctx, authz.BillingView); err != nil {
		return nil, err
	}
	var out []Charge
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.chargesIn(ctx, tx, `WHERE c.app_id = $1 AND c.status IN ('active', 'cancelled') ORDER BY c.created_at DESC LIMIT 100`, appID)
		return err
	})
	return out, err
}

// endCharges stops an app's charges in the store (uninstall, kill switch):
// plans and usage end at the day, unanswered ones expire. One-time charges
// already approved are still billed.
func endCharges(ctx context.Context, tx db.TenantTx, appID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE app_charges SET status = 'cancelled', cancelled_at = now(), version = version + 1
		WHERE app_id = $1 AND status = 'active' AND kind <> 'one_time'`, appID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE app_charges SET status = 'expired', version = version + 1 WHERE app_id = $1 AND status = 'pending'`, appID)
	return err
}

// ---------- the monthly apps bill ----------

// AppBillingArgs bills the stores' apps for the month before (daily, so a
// missed day catches up; each store and month is billed once).
type AppBillingArgs struct{}

func (AppBillingArgs) Kind() string { return "apps.billing" }
func (AppBillingArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByPeriod: time.Hour}}
}

type AppBillingWorker struct {
	river.WorkerDefaults[AppBillingArgs]
	Apps *Service
}

func (w *AppBillingWorker) Work(ctx context.Context, _ *river.Job[AppBillingArgs]) error {
	return w.Apps.BillApps(ctx)
}

func AppBillingJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return AppBillingArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// BillApps issues last month's apps bills and expires unanswered charges.
func (s *Service) BillApps(ctx context.Context) error { return s.BillAppsAt(ctx, s.now()) }

// BillAppsAt bills the month before now's.
func (s *Service) BillAppsAt(ctx context.Context, now time.Time) error {
	end := monthStart(now)
	start := end.AddDate(0, -1, 0)
	// The platform pool reads across stores; each store changes in its own tx.
	rows, err := s.platform.Query(ctx, `SELECT DISTINCT c.store_id FROM app_charges c
		WHERE (c.status = 'pending' AND c.created_at < $2)
		   OR (NOT c.test AND c.activated_at < $1 AND (
		        (c.kind = 'one_time' AND c.billed_through IS NULL AND c.status IN ('active', 'cancelled'))
		     OR (c.kind = 'recurring' AND greatest(coalesce(c.billed_through, c.activated_at), coalesce(c.trial_ends_at, c.activated_at))
		          < least(coalesce(c.cancelled_at, $1), $1))
		     OR (c.kind = 'usage' AND EXISTS (SELECT 1 FROM app_usage_records u WHERE u.store_id = c.store_id AND u.charge_id = c.id
		           AND u.billed_invoice_id IS NULL AND u.created_at < $1))))`, end, now.Add(-pendingChargeTTL))
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	var firstErr error
	for _, storeID := range stores {
		if err := s.billStore(ctx, storeID, start, end, now); err != nil {
			s.log.WarnContext(ctx, "apps: billing", "store_id", storeID, "error", err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

type billedCharge struct {
	id      uuid.UUID
	kind    string
	through time.Time
}

// AppBillLine prices a charge's part of the month [start, end): plans by
// the second they were active after the trial; usage as recorded;
// one-time charges in full.
func appBillLine(kind string, price int64, interval string, activated time.Time, trialEnds, billedThrough, cancelled *time.Time,
	start, end time.Time) (amount int64, from, to time.Time) {
	switch kind {
	case "one_time":
		return price, activated, activated
	case "recurring":
		from = activated
		if trialEnds != nil && trialEnds.After(from) {
			from = *trialEnds
		}
		if billedThrough != nil && billedThrough.After(from) {
			from = *billedThrough
		}
		to = end
		if cancelled != nil && cancelled.Before(to) {
			to = *cancelled
		}
		if !to.After(from) {
			return 0, from, from
		}
		// Bill whole periods by their own length, so a full month is the price.
		period := float64(end.Sub(start))
		if interval == "year" {
			period = float64(365 * 24 * time.Hour)
		}
		return int64(math.Round(float64(price) * float64(to.Sub(from)) / period)), from, to
	}
	return 0, start, end
}

func (s *Service) billStore(ctx context.Context, storeID uuid.UUID, start, end, now time.Time) error {
	if s.bill == nil {
		return nil
	}
	sctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	sctx = audit.WithActor(sctx, audit.Actor{Type: "system", Name: "apps billing"})
	currency, err := s.billingCurrency(ctx, storeID)
	if err != nil {
		return err
	}
	var number string
	var total int64
	var due time.Time
	err = s.tdb.WithStore(sctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(sctx, `UPDATE app_charges SET status = 'expired', version = version + 1 WHERE status = 'pending' AND created_at < $1`,
			now.Add(-pendingChargeTTL)); err != nil {
			return err
		}
		type row struct {
			id, app                   uuid.UUID
			kind, name, interval, cur string
			price                     int64
			activated                 time.Time
			trial, through, cancelled *time.Time
			appName                   string
			partner                   *uuid.UUID
		}
		rows, err := tx.Query(sctx, `SELECT c.id, c.app_id, c.kind, c.name, c."interval", c.currency, c.price_minor, c.activated_at, c.trial_ends_at,
			c.billed_through, c.cancelled_at, a.name, a.partner_app_id FROM app_charges c JOIN apps a ON a.id = c.app_id
			WHERE NOT c.test AND c.activated_at < $1 AND c.status IN ('active', 'cancelled') ORDER BY a.name, c.created_at FOR UPDATE OF c`, end)
		if err != nil {
			return err
		}
		var list []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.app, &r.kind, &r.name, &r.interval, &r.cur, &r.price, &r.activated, &r.trial, &r.through, &r.cancelled,
				&r.appName, &r.partner); err != nil {
				rows.Close()
				return err
			}
			list = append(list, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		var lines []billing.Line
		var marks []billedCharge
		usage := map[uuid.UUID]bool{}
		for _, r := range list {
			if r.partner == nil || r.cur != currency {
				continue
			}
			ref := r.partner.String()
			switch r.kind {
			case "one_time":
				if r.through != nil {
					continue
				}
				lines = append(lines, billing.Line{Description: fmt.Sprintf("%s — %s", r.appName, r.name), Quantity: 1, UnitMinor: r.price,
					AmountMinor: r.price, Ref: ref})
				marks = append(marks, billedCharge{id: r.id, kind: r.kind, through: now})
			case "recurring":
				amount, from, to := appBillLine(r.kind, r.price, r.interval, r.activated, r.trial, r.through, r.cancelled, start, end)
				if amount <= 0 {
					if to.After(r.activated) {
						marks = append(marks, billedCharge{id: r.id, kind: r.kind, through: to})
					}
					continue
				}
				lines = append(lines, billing.Line{Description: fmt.Sprintf("%s — %s (%s – %s)", r.appName, r.name, from.Format("2 Jan"),
					to.Add(-time.Second).Format("2 Jan 2006")), Quantity: 1, UnitMinor: amount, AmountMinor: amount, Ref: ref})
				marks = append(marks, billedCharge{id: r.id, kind: r.kind, through: to})
			case "usage":
				var sum, n int64
				if err := tx.QueryRow(sctx, `SELECT coalesce(sum(amount_minor), 0), count(*) FROM app_usage_records WHERE charge_id = $1
					AND billed_invoice_id IS NULL AND created_at < $2`, r.id, end).Scan(&sum, &n); err != nil {
					return err
				}
				if sum > 0 {
					lines = append(lines, billing.Line{Description: fmt.Sprintf("%s — %s: usage (%d)", r.appName, r.name, n), Quantity: n,
						UnitMinor: 0, AmountMinor: sum, Ref: ref})
					usage[r.id] = true
				}
			}
		}
		if len(lines) == 0 && len(marks) == 0 {
			return nil
		}
		// The invoice is issued in the platform's transaction; if this store's
		// transaction then fails, the next run finds the period billed and
		// marks the same (closed-month) charges with that invoice.
		var invoiceID uuid.UUID
		if len(lines) > 0 {
			err := pgx.BeginFunc(sctx, s.platform, func(ptx pgx.Tx) error {
				var err error
				invoiceID, number, err = s.bill.IssueAppsBill(sctx, ptx, billing.AppsBill{StoreID: storeID, PeriodStart: start, PeriodEnd: end,
					Currency: currency, Lines: lines})
				if err == nil && invoiceID != uuid.Nil {
					err = ptx.QueryRow(sctx, `SELECT total_minor, due_at FROM platform_invoices WHERE id = $1`, invoiceID).Scan(&total, &due)
				}
				return err
			})
			if errors.Is(err, billing.ErrAppsBilled) {
				number = ""
				if err := s.platform.QueryRow(sctx, `SELECT id FROM platform_invoices WHERE store_id = $1 AND kind = 'apps' AND period_start = $2`,
					storeID, start).Scan(&invoiceID); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		for _, m := range marks {
			if _, err := tx.Exec(sctx, `UPDATE app_charges SET billed_through = $2, version = version + 1 WHERE id = $1`, m.id, m.through); err != nil {
				return err
			}
		}
		for id := range usage {
			if _, err := tx.Exec(sctx, `UPDATE app_usage_records SET billed_invoice_id = $2 WHERE charge_id = $1 AND billed_invoice_id IS NULL AND created_at < $3`,
				id, invoiceID, end); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && number != "" {
		s.bill.NotifyAppsBill(ctx, storeID, number, total, currency, due)
	}
	return err
}

// appsBillPaid books each developer's share of a paid apps bill (billing's
// hook, in the platform transaction). They keep all of it up to
// AppFeeFreeMinor of app revenue, then the listing's share.
func (s *Service) appsBillPaid(ctx context.Context, tx pgx.Tx, inv billing.PaidInvoice) error {
	gross := map[uuid.UUID]int64{}
	var order []uuid.UUID
	for _, l := range inv.Lines {
		if l.Kind != "app" || l.AmountMinor <= 0 {
			continue
		}
		id, err := uuid.Parse(l.Ref)
		if err != nil {
			continue
		}
		if _, ok := gross[id]; !ok {
			order = append(order, id)
		}
		gross[id] += l.AmountMinor
	}
	paid := inv.PaidAt
	if paid.IsZero() {
		paid = s.now()
	}
	for _, appID := range order {
		var org uuid.UUID
		var share float64
		if err := tx.QueryRow(ctx, `SELECT p.org_id, coalesce(l.revenue_share_percent::float8, $2) FROM partner_apps p
			LEFT JOIN app_listings l ON l.app_id = p.id WHERE p.id = $1`, appID, defaultShare).Scan(&org, &share); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return err
		}
		var before int64
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(gross_minor), 0) FROM partner_earnings WHERE partner_org_id = $1 AND source = 'app'
			AND status <> 'reversed'`, org).Scan(&before); err != nil {
			return err
		}
		amount := developerShare(gross[appID], before, share)
		if _, err := tx.Exec(ctx, `INSERT INTO partner_earnings (id, partner_org_id, store_id, platform_invoice_id, amount_minor, gross_minor, currency,
			status, source, source_ref, payable_after, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, 'accrued', 'app', $8, $9, $10)
			ON CONFLICT (platform_invoice_id, source_ref) WHERE source = 'app' DO NOTHING`,
			ids.New(), org, inv.StoreID, inv.ID, amount, gross[appID], inv.Currency, appID, paid.Add(AppRefundWindow+24*time.Hour), paid); err != nil {
			return err
		}
	}
	return nil
}

// developerShare: all of gross while the developer's app revenue (before)
// is under AppFeeFreeMinor, the share percent of the rest.
func developerShare(gross, before int64, sharePercent float64) int64 {
	free := AppFeeFreeMinor - before
	if free < 0 {
		free = 0
	}
	if gross <= free {
		return gross
	}
	return free + int64(math.Floor(float64(gross-free)*sharePercent/100))
}

// ---------- partners' earnings ----------

// AppEarning is a developer's share of one app on one paid bill.
type AppEarning struct {
	AppID        uuid.UUID  `json:"app_id"`
	AppName      string     `json:"app_name"`
	GrossMinor   int64      `json:"gross_minor"`
	AmountMinor  int64      `json:"amount_minor"`
	Currency     string     `json:"currency"`
	Status       string     `json:"status"`
	PayableAfter *time.Time `json:"payable_after,omitempty"`
	PaidOut      bool       `json:"paid_out"`
	CreatedAt    time.Time  `json:"created_at"`
}

// AppEarnings lists the organization's app earnings (newest first) and the
// app revenue so far (toward the free threshold).
func (s *Service) AppEarnings(ctx context.Context, userID, orgID uuid.UUID) ([]AppEarning, int64, error) {
	if err := s.requireOrg(ctx, userID, orgID); err != nil {
		return nil, 0, err
	}
	rows, err := s.platform.Query(ctx, `SELECT e.source_ref, coalesce(p.name, ''), coalesce(e.gross_minor, 0), e.amount_minor, e.currency, e.status::text,
		e.payable_after, e.payout_id IS NOT NULL, e.created_at FROM partner_earnings e LEFT JOIN partner_apps p ON p.id = e.source_ref
		WHERE e.partner_org_id = $1 AND e.source = 'app' ORDER BY e.created_at DESC LIMIT 500`, orgID)
	if err != nil {
		return nil, 0, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AppEarning, error) {
		var e AppEarning
		err := r.Scan(&e.AppID, &e.AppName, &e.GrossMinor, &e.AmountMinor, &e.Currency, &e.Status, &e.PayableAfter, &e.PaidOut, &e.CreatedAt)
		return e, err
	})
	if err != nil {
		return nil, 0, err
	}
	if out == nil {
		out = []AppEarning{}
	}
	var total int64
	err = s.platform.QueryRow(ctx, `SELECT coalesce(sum(gross_minor), 0) FROM partner_earnings WHERE partner_org_id = $1 AND source = 'app' AND status <> 'reversed'`,
		orgID).Scan(&total)
	return out, total, err
}

// SetBilling connects the apps bill (billing issues it, and books
// developers' shares when it's paid).
func (s *Service) SetBilling(b *billing.Service) {
	s.bill = b
	if b != nil {
		b.OnInvoicePaid("apps", s.appsBillPaid)
	}
}
