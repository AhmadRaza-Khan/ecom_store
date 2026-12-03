package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Billing engine (specs 29 §2, §5). Sooquna's subscriptions are collected
// by a recurring gateway (SkipCash): the merchant pays the first charge on
// the gateway's page (a checkout), then the gateway charges the card every
// period and calls our webhook. We confirm every charge with the gateway,
// issue an invoice for it, and run dunning when a charge fails or doesn't
// arrive: reminders on days 1, 3, 5 and 7, the store frozen on day 14
// (storefront password page, admin billing-only), closed on day 60.

// Config is the business side of billing (env, see internal/app).
type Config struct {
	AdminURL string // https://admin.sooquna.com
	APIURL   string // hosts /hooks/billing/{gateway}
	// TaxRateBP: tax on Sooquna's invoices in basis points (Qatar: 0).
	TaxRateBP int64
	// FreezeAfterDays / CloseAfterDays count from the first unpaid due date.
	FreezeAfterDays int
	CloseAfterDays  int
	// MaxFailedCharges: failed charges the gateway allows before ending a
	// recurring subscription.
	MaxFailedCharges int
	// RequirePaymentAfterTrial: a trial that ends without a plan goes into
	// dunning (specs 29 §1, a business switch).
	RequirePaymentAfterTrial bool
	Company                  Company
}

// Company is who issues Sooquna's invoices.
type Company struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Licence string `json:"licence"`
	TaxID   string `json:"tax_id"`
	Email   string `json:"email"`
}

func (c Config) withDefaults() Config {
	if c.FreezeAfterDays <= 0 {
		c.FreezeAfterDays = 14
	}
	if c.CloseAfterDays <= c.FreezeAfterDays {
		c.CloseAfterDays = 60
	}
	if c.MaxFailedCharges <= 0 {
		c.MaxFailedCharges = 3
	}
	return c
}

// dunningDays: reminders after the first unpaid due date.
var dunningDays = []int{1, 3, 5, 7}

// StoreCache drops a store's cached context after its status changes.
type StoreCache interface {
	InvalidateStore(ctx context.Context, id uuid.UUID) error
}

// PDFRenderer turns an HTML page into a PDF (Gotenberg).
type PDFRenderer interface {
	Render(ctx context.Context, html string) ([]byte, error)
}

func (s *Service) Configure(cfg Config, stores StoreCache, pdf PDFRenderer) {
	s.cfg, s.stores, s.pdf = cfg.withDefaults(), stores, pdf
}

// UseGateway replaces the gateway and business config, keeping the rest
// of the wiring (tests, and switching gateways).
func (s *Service) UseGateway(cfg Config, gw Gateway) { s.cfg, s.gw = cfg.withDefaults(), gw }

// SetClock replaces the clock (time-travel tests).
func (s *Service) SetClock(c clock.Clock) { s.clock = c }

// Gateway reports the gateway in use (nil: online payment unavailable).
func (s *Service) Gateway(ctx context.Context) Gateway { return s.gateway(ctx) }

var (
	ErrBillingUnavailable = errs.Unavailable("billing_unavailable", "Online payment isn't available yet. Contact us to pay by bank transfer.", nil)
	ErrDevelopmentStore   = errs.Invalid("development_store", "Development stores are free while you build. They get a plan once transferred to a client.")
	ErrStoreClosed        = errs.Conflict("store_closed", "This store is closed.")
	ErrSamePlan           = errs.Conflict("same_plan", "You're already on this plan.")
	ErrCheckoutNotFound   = errs.NotFound("checkout_not_found", "Payment not found.")
)

// sub is a store's subscription with its plan and store.
type sub struct {
	ID, StoreID, OrgID, PlanID      uuid.UUID
	StoreName, StoreHandle          string
	StoreStatus                     tenancy.Status
	Development                     bool
	PlanKey, PlanFamily, PlanName   string
	Interval, Currency              string
	PriceMinor                      int64
	Status                          string
	PeriodStart, PeriodEnd          time.Time
	TrialEndsAt                     *time.Time
	Gateway, GatewayRef             *string
	CardBrand, CardLast4            *string
	LastPaidAt, PastDueSince        *time.Time
	DunningStep                     int
	FrozenAt, CancelRequestedAt     *time.Time
	GatewayCancelledAt, CancelledAt *time.Time
	PromoCode                       *string
	Version                         int32
}

const subColumns = `su.id, su.store_id, st.org_id, su.plan_id, st.name, st.handle::text, st.status::text, st.is_development,
	p.key, p.family, p.name, p.interval, p.currency, p.price_minor, su.status::text, su.current_period_start, su.current_period_end,
	su.trial_ends_at, su.gateway, su.gateway_subscription_ref, su.card_brand, su.card_last4, su.last_paid_at, su.past_due_since,
	su.dunning_step, su.frozen_at, su.cancel_requested_at, su.gateway_cancelled_at, su.cancelled_at, su.promo_code::text, su.version
	FROM subscriptions su JOIN stores st ON st.id = su.store_id JOIN plans p ON p.id = su.plan_id`

func scanSub(row pgx.Row) (sub, error) {
	var x sub
	var status string
	err := row.Scan(&x.ID, &x.StoreID, &x.OrgID, &x.PlanID, &x.StoreName, &x.StoreHandle, &status, &x.Development,
		&x.PlanKey, &x.PlanFamily, &x.PlanName, &x.Interval, &x.Currency, &x.PriceMinor, &x.Status, &x.PeriodStart, &x.PeriodEnd,
		&x.TrialEndsAt, &x.Gateway, &x.GatewayRef, &x.CardBrand, &x.CardLast4, &x.LastPaidAt, &x.PastDueSince,
		&x.DunningStep, &x.FrozenAt, &x.CancelRequestedAt, &x.GatewayCancelledAt, &x.CancelledAt, &x.PromoCode, &x.Version)
	x.StoreStatus = tenancy.Status(status)
	return x, err
}

func (s *Service) loadSub(ctx context.Context, q pgx.Tx, storeID uuid.UUID, lock bool) (sub, error) {
	sql := `SELECT ` + subColumns + ` WHERE su.store_id = $1`
	if lock {
		sql += ` FOR UPDATE OF su`
	}
	x, err := scanSub(q.QueryRow(ctx, sql, storeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return x, errs.NotFound("subscription_not_found", "This store has no subscription.")
	}
	return x, err
}

// paidThrough reports whether the subscription's current period is paid
// through the gateway (so unused time can be credited on a plan change).
func (x sub) paidThrough(now time.Time) bool {
	return x.Status == "active" && x.LastPaidAt != nil && x.Gateway != nil && now.Before(x.PeriodEnd)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ---------- events ----------

func (s *Service) event(ctx context.Context, tx pgx.Tx, storeID uuid.UUID, kind, actor string, data map[string]any) error {
	raw, _ := json.Marshal(data)
	if actor == "" {
		actor = "system"
	}
	_, err := tx.Exec(ctx, `INSERT INTO billing_events (id, store_id, kind, data, actor, created_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		ids.New(), storeID, kind, raw, actor, s.clock.Now())
	return err
}

// ---------- invoices ----------

// issue numbers a draft invoice (in tx: numbers have no gaps) and snapshots
// who it's billed to. status is open (due) or paid.
func (s *Service) issue(ctx context.Context, tx pgx.Tx, invoiceID uuid.UUID, status string, dueAt *time.Time) (string, error) {
	var n int64
	if err := tx.QueryRow(ctx, `UPDATE platform_invoice_counter SET last = last + 1 WHERE id = 1 RETURNING last`).Scan(&n); err != nil {
		return "", err
	}
	number := fmt.Sprintf("SQ-%06d", n)
	now := s.clock.Now()
	var paidAt *time.Time
	if status == "paid" {
		paidAt = &now
	}
	_, err := tx.Exec(ctx, `UPDATE platform_invoices i SET number = $2, status = $3::platform_invoice_status, issued_at = $4::timestamptz, paid_at = $5::timestamptz, due_at = coalesce($6::timestamptz, $4::timestamptz),
		bill_to = jsonb_build_object('store', st.name, 'store_handle', st.handle::text, 'organization', coalesce(o.name, st.name),
		  'legal_name', coalesce(ba.legal_name, ''), 'email', coalesce(nullif(ba.billing_email, ''), (SELECT u.email::text FROM store_members m JOIN users u ON u.id = m.user_id WHERE m.store_id = st.id AND m.kind = 'owner' LIMIT 1)),
		  'tax_id', coalesce(ba.tax_id, ''), 'address', coalesce(ba.address, '{}'::jsonb), 'company', $7::jsonb)
		FROM stores st LEFT JOIN organizations o ON o.id = st.org_id LEFT JOIN billing_accounts ba ON ba.org_id = st.org_id
		WHERE i.id = $1 AND st.id = i.store_id`, invoiceID, number, status, now, paidAt, dueAt, mustJSON(s.cfg.Company))
	return number, err
}

// org is an organization id for an insert (NULL for stores made before organizations).
func org(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// insertInvoice adds a draft invoice.
func (s *Service) insertInvoice(ctx context.Context, tx pgx.Tx, x sub, kind string, planID uuid.UUID, start, end *time.Time, lines []Line,
	subtotal, discount, credit, taxMinor int64, currency, createdBy string) (uuid.UUID, error) {
	id := ids.New()
	total := subtotal - discount - credit + taxMinor
	_, err := tx.Exec(ctx, `INSERT INTO platform_invoices (id, org_id, store_id, subscription_id, plan_id, kind, period_start, period_end, currency,
		lines, subtotal_minor, discount_minor, credit_minor, tax_minor, total_minor, status, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, 'draft', $16, $17)`,
		id, org(x.OrgID), x.StoreID, x.ID, planID, kind, start, end, currency, mustJSON(lines), subtotal, discount, credit, taxMinor, total, createdBy, s.clock.Now())
	return id, err
}

// ---------- store status ----------

// setStoreStatus moves the store along its lifecycle (in tx); callers
// invalidate the store's cache after commit.
func (s *Service) setStoreStatus(ctx context.Context, tx pgx.Tx, x sub, to tenancy.Status) (bool, error) {
	if x.StoreStatus == to || !x.StoreStatus.CanTransitionTo(to) {
		return false, nil
	}
	_, err := tx.Exec(ctx, `UPDATE stores SET status = $2::text::store_status,
		closed_at = CASE WHEN $2::text = 'closed' THEN now() ELSE closed_at END, version = version + 1 WHERE id = $1`, x.StoreID, string(to))
	if err != nil {
		return false, err
	}
	return true, s.event(ctx, tx, x.StoreID, "store_"+string(to), "", map[string]any{"from": string(x.StoreStatus)})
}

// refresh drops cached plan and store state after a committed change.
func (s *Service) refresh(ctx context.Context, storeID uuid.UUID, storeChanged bool) {
	_ = s.rc.Del(ctx, planKeyFor(storeID)).Err()
	if !storeChanged {
		return
	}
	if s.stores != nil {
		if err := s.stores.InvalidateStore(ctx, storeID); err != nil {
			s.log.WarnContext(ctx, "billing: store cache invalidation failed", slog.String("store_id", storeID.String()), slog.Any("error", err))
		}
	}
	_ = cache.ForStore(storeID).BumpEpoch(ctx, s.rc)
}

func (s *Service) notify(ctx context.Context, storeID uuid.UUID, typ string, vars map[string]string) {
	if s.notifier == nil {
		return
	}
	if err := s.notifier.NotifyOwner(ctx, storeID, typ, vars); err != nil {
		s.log.WarnContext(ctx, "billing notification failed", slog.String("type", typ), slog.String("store_id", storeID.String()), slog.Any("error", err))
	}
}

// money formats minor units for messages ("QAR 170.00").
func money(minor int64, currency string) string { return currency + " " + MinorToDecimal(minor) }

// partnerAccrual books the referring partner's share of a paid invoice
// (specs 05: on paid invoices only, reversed on refund).
func (s *Service) partnerAccrual(ctx context.Context, tx pgx.Tx, storeID, invoiceID uuid.UUID) error {
	_, err := tx.Exec(ctx, `INSERT INTO partner_earnings (id, partner_org_id, store_id, platform_invoice_id, amount_minor, currency, status, created_at)
		SELECT $3, r.partner_org_id, r.store_id, i.id, floor((i.total_minor - i.tax_minor) * r.share_percent / 100)::bigint, i.currency, 'accrued', $4::timestamptz
		FROM partner_referrals r JOIN platform_invoices i ON i.id = $2
		WHERE r.store_id = $1 AND $4::timestamptz BETWEEN r.started_at AND r.ends_at AND i.total_minor > 0
		ON CONFLICT (platform_invoice_id) WHERE platform_invoice_id IS NOT NULL AND source <> 'app' DO NOTHING`, storeID, invoiceID, ids.New(), s.clock.Now())
	return err
}

// doha: dates in billing messages are Qatar dates.
var doha = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Qatar"); err == nil {
		return l
	}
	return time.FixedZone("AST", 3*3600)
}()
