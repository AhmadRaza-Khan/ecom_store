package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// ---------- quotes ----------

type planRow struct {
	ID                 uuid.UUID
	Key, Family, Name  string
	Interval, Currency string
	PriceMinor         int64
	Limits             map[string]int64
	Active, Public     bool
}

func loadPlan(ctx context.Context, tx pgx.Tx, key string) (planRow, error) {
	var p planRow
	var limits []byte
	err := tx.QueryRow(ctx, `SELECT id, key, family, name, interval, currency, price_minor, limits, active, visible_public FROM plans WHERE key = $1`, key).
		Scan(&p.ID, &p.Key, &p.Family, &p.Name, &p.Interval, &p.Currency, &p.PriceMinor, &limits, &p.Active, &p.Public)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrPlanUnavailable
	}
	_ = json.Unmarshal(limits, &p.Limits)
	return p, err
}

var (
	ErrPromoInvalid = errs.Invalid("promo_invalid", "This promo code isn't valid.", errs.FieldError{Field: "promo_code", Code: "invalid"})
	ErrPromoPlan    = errs.Invalid("promo_invalid", "This promo code doesn't apply to this plan.", errs.FieldError{Field: "promo_code", Code: "plan"})
)

// promo checks a code for a store and plan.
func (s *Service) promo(ctx context.Context, tx pgx.Tx, x sub, family, code string) (*PromoRules, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, nil
	}
	var raw []byte
	var active bool
	var expires *time.Time
	var maxRed *int32
	var red int32
	err := tx.QueryRow(ctx, `SELECT rules, active, expires_at, max_redemptions, redemptions FROM promo_codes WHERE code = $1`, code).
		Scan(&raw, &active, &expires, &maxRed, &red)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrPromoInvalid
	}
	if err != nil {
		return nil, err
	}
	if !active || (expires != nil && !s.clock.Now().Before(*expires)) || (maxRed != nil && red >= *maxRed) {
		return nil, ErrPromoInvalid
	}
	var r PromoRules
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, ErrPromoInvalid
	}
	if len(r.Plans) > 0 && !contains(r.Plans, family) {
		return nil, ErrPromoPlan
	}
	if r.FirstSubscriptionOnly {
		var paid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_invoices WHERE org_id = $1 AND status = 'paid' AND total_minor > 0)`, x.OrgID).Scan(&paid); err != nil {
			return nil, err
		}
		if paid {
			return nil, errs.Invalid("promo_invalid", "This promo code is for a first subscription.", errs.FieldError{Field: "promo_code", Code: "first_only"})
		}
	}
	return &r, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Service) credits(ctx context.Context, tx pgx.Tx, x sub, currency string) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount_minor - used_minor), 0) FROM billing_credits
		WHERE org_id = $1 AND currency = $2 AND (store_id IS NULL OR store_id = $3) AND (expires_at IS NULL OR expires_at > $4)`,
		x.OrgID, currency, x.StoreID, s.clock.Now()).Scan(&n)
	return n, err
}

// checkoutKind tells what paying for plan would do.
func (x sub) checkoutKind(planID uuid.UUID) (string, error) {
	paying := x.Gateway != nil && x.LastPaidAt != nil && x.GatewayCancelledAt == nil && x.CancelledAt == nil
	switch {
	case x.Status == "cancelled" && x.StoreStatus == tenancy.StatusClosed:
		return "", ErrStoreClosed
	case !paying:
		if x.LastPaidAt != nil {
			return "reactivate", nil
		}
		return "subscribe", nil
	case x.Status == "past_due" || x.Status == "frozen":
		return "reactivate", nil
	case planID == x.PlanID:
		return "", ErrSamePlan
	}
	return "change_plan", nil
}

type quoted struct {
	Sub   sub
	Plan  planRow
	Kind  string
	Quote Quote
	Promo string
}

func (s *Service) quote(ctx context.Context, tx pgx.Tx, storeID uuid.UUID, planKey, promoCode string) (quoted, error) {
	x, err := s.loadSub(ctx, tx, storeID, true)
	if err != nil {
		return quoted{}, err
	}
	if x.Development {
		return quoted{}, ErrDevelopmentStore
	}
	p, err := loadPlan(ctx, tx, planKey)
	if err != nil {
		return quoted{}, err
	}
	// Plans on sale, or the store's own plan (reactivating a retired one).
	if !p.Active || (!p.Public && p.ID != x.PlanID) {
		return quoted{}, ErrPlanUnavailable
	}
	now := s.clock.Now()
	kind, err := x.checkoutKind(p.ID)
	if err != nil {
		return quoted{}, err
	}
	if promoCode == "" {
		promoCode = str(x.PromoCode)
	}
	rules, err := s.promo(ctx, tx, x, p.Family, promoCode)
	if err != nil {
		return quoted{}, err
	}
	if rules == nil {
		promoCode = ""
	}
	credits, err := s.credits(ctx, tx, x, p.Currency)
	if err != nil {
		return quoted{}, err
	}
	in := QuoteInput{Now: now, PlanName: p.Name, PriceMinor: p.PriceMinor, Currency: p.Currency, TaxRateBP: s.cfg.TaxRateBP,
		PromoCode: promoCode, Promo: rules, CreditsMinor: credits}
	if kind == "change_plan" && x.paidThrough(now) {
		in.OldPlanName, in.OldPriceMinor, in.OldPeriodStart, in.OldPeriodEnd, in.OldPaid = x.PlanName, x.PriceMinor, x.PeriodStart, x.PeriodEnd, true
	}
	return quoted{Sub: x, Plan: p, Kind: kind, Quote: BuildQuote(in), Promo: promoCode}, nil
}

// Preview prices a plan for the store without starting anything (?preview=true).
func (s *Service) Preview(ctx context.Context, storeID uuid.UUID, planKey, promoCode string) (map[string]any, error) {
	var out map[string]any
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q, err := s.quote(ctx, tx, storeID, planKey, promoCode)
		if err != nil {
			return err
		}
		if err := s.checkLimits(ctx, tx, storeID, q.Plan); err != nil {
			return err
		}
		out = map[string]any{"kind": q.Kind, "plan": q.Plan.Key, "quote": q.Quote, "promo_code": q.Promo,
			"next_charge_at": NextPeriod(s.clock.Now(), q.Plan.Interval)}
		return nil
	})
	return out, err
}

// ---------- limits ----------

// Usage is what a store uses of its plan's limits.
type Usage struct {
	StaffSeats int64 `json:"staff_seats"`
	Locations  int64 `json:"locations"`
	Locales    int64 `json:"locales"`
	FilesBytes int64 `json:"files_bytes"`
}

func (s *Service) usage(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, storeID uuid.UUID) (Usage, error) {
	var u Usage
	err := q.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM store_members WHERE store_id = $1 AND kind = 'staff')
		  + (SELECT count(*) FROM store_invitations WHERE store_id = $1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()),
		(SELECT count(*) FROM locations WHERE store_id = $1 AND is_active),
		(SELECT count(*) FROM store_locales WHERE store_id = $1),
		coalesce((SELECT bytes_used FROM storage_usage WHERE store_id = $1), 0)`, storeID).
		Scan(&u.StaffSeats, &u.Locations, &u.Locales, &u.FilesBytes)
	return u, err
}

// Usage reports the store's usage (Settings > Plan meters).
func (s *Service) Usage(ctx context.Context, storeID uuid.UUID) (Usage, error) {
	return s.usage(ctx, s.pool, storeID)
}

// checkLimits refuses a plan the store has outgrown (a downgrade): the
// merchant removes what's over first (specs 29 §2).
func (s *Service) checkLimits(ctx context.Context, tx pgx.Tx, storeID uuid.UUID, p planRow) error {
	u, err := s.usage(ctx, tx, storeID)
	if err != nil {
		return err
	}
	over := []string{}
	check := func(used int64, key, what string) {
		if limit, ok := p.Limits[key]; ok && used > limit {
			over = append(over, fmt.Sprintf("%s (%d of %d)", what, used, limit))
		}
	}
	check(u.StaffSeats, "staff_seats", "staff accounts")
	check(u.Locations, "locations", "locations")
	check(u.Locales, "locales", "languages")
	if gb, ok := p.Limits["files_gb"]; ok && u.FilesBytes > gb<<30 {
		over = append(over, fmt.Sprintf("file storage (%.1f GB of %d GB)", float64(u.FilesBytes)/(1<<30), gb))
	}
	if len(over) > 0 {
		return errs.Conflict("plan_limits", fmt.Sprintf("Your store uses more than the %s plan includes: %s. Remove what's over first.", p.Name, strings.Join(over, ", ")))
	}
	return nil
}

// ---------- checkout ----------

// Checkout is a hosted payment page the merchant is sent to.
type Checkout struct {
	ID         uuid.UUID `json:"id"`
	Kind       string    `json:"kind"`
	Status     string    `json:"status"`
	PayURL     string    `json:"pay_url,omitempty"`
	FirstMinor int64     `json:"first_amount_minor"`
	Currency   string    `json:"currency"`
	Plan       string    `json:"plan"`
	Reason     string    `json:"failure_reason,omitempty"`
}

// customer: who pays (the billing profile, else the store owner).
func (s *Service) customer(ctx context.Context, x sub) (Customer, error) {
	var c Customer
	var name string
	var phone *string
	var addr []byte
	err := s.pool.QueryRow(ctx, `SELECT u.name, coalesce(nullif(ba.billing_email, ''), u.email::text), coalesce(nullif(ba.phone, ''), u.phone), coalesce(ba.address, '{}'::jsonb)
		FROM store_members m JOIN users u ON u.id = m.user_id LEFT JOIN billing_accounts ba ON ba.org_id = $2
		WHERE m.store_id = $1 AND m.kind = 'owner'`, x.StoreID, x.OrgID).Scan(&name, &c.Email, &phone, &addr)
	if err != nil {
		return c, err
	}
	first, last, _ := strings.Cut(strings.TrimSpace(name), " ")
	c.FirstName, c.LastName = first, strings.TrimSpace(last)
	if c.FirstName == "" {
		c.FirstName = "Sooquna"
	}
	if c.LastName == "" {
		c.LastName = "Merchant"
	}
	c.Phone = str(phone)
	var a struct {
		Address1 string `json:"address1"`
		City     string `json:"city"`
		Country  string `json:"country"`
	}
	_ = json.Unmarshal(addr, &a)
	c.Street, c.City, c.Country = a.Address1, a.City, a.Country
	if c.Country == "" {
		c.Country = "QA"
	}
	if c.Phone == "" {
		// SkipCash needs a phone; owners without one get the store's support line.
		c.Phone = "+97400000000"
	}
	return c, nil
}

// StartCheckout prices the plan and opens the gateway's page for its first
// payment (and the recurring schedule after it).
func (s *Service) StartCheckout(ctx context.Context, storeID, userID uuid.UUID, planKey, promoCode string) (Checkout, error) {
	gw := s.gateway(ctx)
	if gw == nil {
		return Checkout{}, ErrBillingUnavailable
	}
	var q quoted
	var co Checkout
	now := s.clock.Now()
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if q, err = s.quote(ctx, tx, storeID, planKey, promoCode); err != nil {
			return err
		}
		if err := s.checkLimits(ctx, tx, storeID, q.Plan); err != nil {
			return err
		}
		inv, err := s.insertInvoice(ctx, tx, q.Sub, "subscription", q.Plan.ID, nil, nil, q.Quote.Lines,
			q.Quote.SubtotalMinor, q.Quote.DiscountMinor, q.Quote.CreditMinor, q.Quote.TaxMinor, q.Plan.Currency, userID.String())
		if err != nil {
			return err
		}
		co = Checkout{ID: ids.New(), Kind: q.Kind, Status: "pending", FirstMinor: q.Quote.TotalMinor, Currency: q.Plan.Currency, Plan: q.Plan.Key}
		var replaces *string
		if q.Sub.GatewayRef != nil && q.Sub.GatewayCancelledAt == nil {
			replaces = q.Sub.GatewayRef
		}
		_, err = tx.Exec(ctx, `INSERT INTO billing_checkouts (id, store_id, org_id, subscription_id, invoice_id, plan_id, kind, gateway, amount_minor,
			first_amount_minor, currency, credit_minor, promo_code, replaces_ref, created_by, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, nullif($13, ''), $14, $15, $16)`,
			co.ID, storeID, org(q.Sub.OrgID), q.Sub.ID, inv, q.Plan.ID, q.Kind, gw.Name(), q.Quote.RecurringMinor, q.Quote.TotalMinor,
			q.Plan.Currency, q.Quote.CreditMinor, q.Promo, replaces, userID, now)
		return err
	})
	if err != nil {
		return Checkout{}, err
	}
	cust, err := s.customer(ctx, q.Sub)
	if err != nil {
		return Checkout{}, err
	}
	ref, payURL, err := gw.StartRecurring(ctx, RecurringRequest{
		Reference: co.ID.String(), AmountMinor: q.Quote.RecurringMinor, FirstMinor: q.Quote.TotalMinor, Currency: q.Plan.Currency,
		PlanName: fmt.Sprintf("Sooquna %s (%s)", q.Plan.Name, q.Sub.StoreHandle), Interval: q.Plan.Interval,
		// SkipCash charges on the start date: today, so the first payment is
		// taken at checkout (a later date only saves the card and shows 0.00).
		// It refuses an end date over 3650 days after the start; 9 years
		// stays clear of that (leap days).
		StartDate: now, EndDate: now.AddDate(9, 0, 0), MaxFailures: s.cfg.MaxFailedCharges,
		Customer: cust, Description: fmt.Sprintf("%s plan for %s", q.Plan.Name, q.Sub.StoreName),
		ReturnURL:  fmt.Sprintf("%s/store/%s/settings/subscription?checkout=%s", strings.TrimRight(s.cfg.AdminURL, "/"), q.Sub.StoreHandle, co.ID),
		WebhookURL: strings.TrimRight(s.cfg.APIURL, "/") + "/hooks/billing/" + gw.Name(),
	})
	if err != nil {
		_, _ = s.pool.Exec(ctx, `UPDATE billing_checkouts SET status = 'failed', failure_reason = $2, completed_at = now() WHERE id = $1`, co.ID, err.Error())
		s.log.WarnContext(ctx, "billing: gateway refused the checkout", slog.String("store_id", storeID.String()), slog.Any("error", err))
		return Checkout{}, errs.Unavailable("gateway_error", "The payment page couldn't be opened. Try again in a moment.", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE billing_checkouts SET gateway_ref = $2, pay_url = $3 WHERE id = $1`, co.ID, ref, payURL); err != nil {
		return Checkout{}, err
	}
	co.PayURL = payURL
	return co, nil
}

type checkoutRow struct {
	ID, StoreID, SubID, PlanID uuid.UUID
	InvoiceID                  *uuid.UUID
	Kind, Gateway, Status      string
	GatewayRef, ReplacesRef    *string
	PromoCode                  *string
	Amount, First, Credit      int64
	Currency                   string
	CreatedAt                  time.Time
}

func getCheckout(ctx context.Context, tx pgx.Tx, id uuid.UUID, lock bool) (checkoutRow, error) {
	sql := `SELECT id, store_id, subscription_id, coalesce(plan_id, '00000000-0000-0000-0000-000000000000'::uuid), invoice_id, kind, gateway, status, gateway_ref, replaces_ref, promo_code::text,
		amount_minor, first_amount_minor, credit_minor, currency, created_at FROM billing_checkouts WHERE id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	var c checkoutRow
	err := tx.QueryRow(ctx, sql, id).Scan(&c.ID, &c.StoreID, &c.SubID, &c.PlanID, &c.InvoiceID, &c.Kind, &c.Gateway, &c.Status, &c.GatewayRef,
		&c.ReplacesRef, &c.PromoCode, &c.Amount, &c.First, &c.Credit, &c.Currency, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCheckoutNotFound
	}
	return c, err
}

// GetCheckout returns a checkout, first asking the gateway how its payment
// went (the return page doesn't wait for the webhook).
func (s *Service) GetCheckout(ctx context.Context, storeID, id uuid.UUID) (Checkout, error) {
	if err := s.SyncCheckout(ctx, id); err != nil && !errors.Is(err, ErrCheckoutNotFound) {
		s.log.WarnContext(ctx, "billing: checkout sync failed", slog.String("checkout_id", id.String()), slog.Any("error", err))
	}
	var co Checkout
	var plan string
	err := s.pool.QueryRow(ctx, `SELECT c.id, c.kind, c.status, coalesce(c.pay_url, ''), c.first_amount_minor, c.currency, coalesce(p.key, ''), c.failure_reason
		FROM billing_checkouts c LEFT JOIN plans p ON p.id = c.plan_id WHERE c.id = $1 AND c.store_id = $2`, id, storeID).
		Scan(&co.ID, &co.Kind, &co.Status, &co.PayURL, &co.FirstMinor, &co.Currency, &plan, &co.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return co, ErrCheckoutNotFound
	}
	co.Plan = plan
	return co, err
}

// SyncCheckout settles a pending checkout from the gateway's answer.
func (s *Service) SyncCheckout(ctx context.Context, id uuid.UUID) error {
	gw := s.gateway(ctx)
	if gw == nil {
		return nil
	}
	var ref *string
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT gateway_ref, status FROM billing_checkouts WHERE id = $1`, id).Scan(&ref, &status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCheckoutNotFound
		}
		return err
	}
	if status != "pending" || ref == nil {
		return nil
	}
	pay, err := gw.Payment(ctx, *ref)
	if err != nil {
		return err
	}
	return s.settleCheckout(ctx, id, pay)
}

// settleCheckout applies a checkout's first payment as the gateway reports it.
func (s *Service) settleCheckout(ctx context.Context, id uuid.UUID, pay GatewayPayment) error {
	switch pay.State {
	case "paid":
		return s.applyCheckoutPaid(ctx, id, pay)
	case "failed", "cancelled":
		_, err := s.pool.Exec(ctx, `UPDATE billing_checkouts SET status = $2, completed_at = $3, failure_reason = $4 WHERE id = $1 AND status = 'pending'`,
			id, map[string]string{"failed": "failed", "cancelled": "cancelled"}[pay.State], s.clock.Now(), "The payment was "+pay.State+".")
		return err
	}
	return nil
}

// applyCheckoutPaid: the first payment of a plan went through. The invoice
// is issued paid, credits are used or kept, the plan and period start now,
// the old recurring subscription is cancelled, and a frozen or trial store
// becomes active. Idempotent (webhook, return page and sync can all call it).
func (s *Service) applyCheckoutPaid(ctx context.Context, id uuid.UUID, pay GatewayPayment) error {
	now := s.clock.Now()
	var c checkoutRow
	var x sub
	var number, planName string
	var storeChanged, done bool
	var leftover int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if c, err = getCheckout(ctx, tx, id, true); err != nil {
			return err
		}
		if c.Status == "paid" {
			done = true
			return nil
		}
		if c.Kind == "purchase" { // one-off: see applyPurchasePaid
			return errPurchase
		}
		if x, err = s.loadSub(ctx, tx, c.StoreID, true); err != nil {
			return err
		}
		if pay.AmountMinor != 0 && pay.AmountMinor != c.First {
			if err := s.event(ctx, tx, c.StoreID, "amount_mismatch", "", map[string]any{"checkout_id": c.ID, "expected_minor": c.First, "paid_minor": pay.AmountMinor}); err != nil {
				return err
			}
		}
		p, err := planByID(ctx, tx, c.PlanID)
		if err != nil {
			return err
		}
		planName = p.Name
		end := NextPeriod(c.CreatedAt, p.Interval) // the gateway's schedule starts here
		if !end.After(now) {
			end = NextPeriod(now, p.Interval)
		}
		if c.InvoiceID != nil {
			if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET period_start = $2, period_end = $3 WHERE id = $1`, *c.InvoiceID, now, end); err != nil {
				return err
			}
			if number, err = s.issue(ctx, tx, *c.InvoiceID, "paid", nil); err != nil {
				return err
			}
			if err := s.partnerAccrual(ctx, tx, c.StoreID, *c.InvoiceID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status,
			card_brand, card_last4, recurring_ref, raw) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'paid', nullif($9, ''), nullif($10, ''), nullif($11, ''), $12)
			ON CONFLICT (gateway, ref, kind) DO NOTHING`, ids.New(), c.InvoiceID, c.StoreID, org(x.OrgID), c.Gateway, pay.Ref, cmpAmount(pay.AmountMinor, c.First),
			c.Currency, pay.CardBrand, pay.CardLast4, pay.RecurringRef, mustJSON(pay.Raw)); err != nil {
			return err
		}
		if leftover, err = s.settleCredits(ctx, tx, x, c, p); err != nil {
			return err
		}
		if c.PromoCode != nil {
			if _, err := tx.Exec(ctx, `UPDATE promo_codes SET redemptions = redemptions + 1 WHERE code = $1`, *c.PromoCode); err != nil {
				return err
			}
		}
		// A reactivation starts a new period: what went unpaid while the store was in dunning isn't collected.
		if c.Kind == "reactivate" {
			if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET status = 'uncollectible' WHERE subscription_id = $1 AND status = 'open'`, x.ID); err != nil {
				return err
			}
		}
		ref := pay.RecurringRef
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET plan_id = $2, status = 'active', gateway = $3, gateway_subscription_ref = nullif($4, ''),
			card_brand = coalesce(nullif($5, ''), card_brand), card_last4 = coalesce(nullif($6, ''), card_last4),
			current_period_start = $7, current_period_end = $8, last_paid_at = $7, past_due_since = NULL, dunning_step = 0, frozen_at = NULL,
			cancel_requested_at = NULL, gateway_cancelled_at = NULL, cancelled_at = NULL, promo_code = NULL, billing_currency = $9,
			trial_reminders_sent = 3, version = version + 1 WHERE id = $1`,
			x.ID, c.PlanID, c.Gateway, ref, pay.CardBrand, pay.CardLast4, now, end, c.Currency); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE billing_checkouts SET status = 'paid', completed_at = $2 WHERE id = $1`, c.ID, now); err != nil {
			return err
		}
		if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusActive); err != nil {
			return err
		}
		kind := map[string]string{"subscribe": "subscribed", "change_plan": "plan_changed", "reactivate": "reactivated"}[c.Kind]
		return s.event(ctx, tx, c.StoreID, kind, "", map[string]any{"plan": p.Key, "from_plan": x.PlanKey, "invoice": number,
			"amount_minor": c.First, "recurring_minor": c.Amount, "currency": c.Currency, "period_end": end, "credit_left_minor": leftover})
	})
	if errors.Is(err, errPurchase) {
		return s.applyPurchasePaid(ctx, id, pay)
	}
	if err != nil || done {
		return err
	}
	s.refresh(ctx, c.StoreID, storeChanged)
	if c.ReplacesRef != nil && (pay.RecurringRef == "" || *c.ReplacesRef != pay.RecurringRef) {
		s.cancelReplaced(ctx, c.ID, *c.ReplacesRef)
	}
	s.notify(ctx, c.StoreID, "billing_payment_succeeded", map[string]string{"amount": money(c.First, c.Currency), "invoice": number,
		"plan": planName, "event": c.ID.String()})
	return nil
}

func cmpAmount(paid, expected int64) int64 {
	if paid > 0 {
		return paid
	}
	return expected
}

func planByID(ctx context.Context, tx pgx.Tx, id uuid.UUID) (planRow, error) {
	var key string
	if err := tx.QueryRow(ctx, `SELECT key FROM plans WHERE id = $1`, id).Scan(&key); err != nil {
		return planRow{}, err
	}
	return loadPlan(ctx, tx, key)
}

// settleCredits uses the account credits a checkout applied (oldest
// first) and keeps unused time that didn't fit in the first payment as a new
// credit. Returns that leftover.
func (s *Service) settleCredits(ctx context.Context, tx pgx.Tx, x sub, c checkoutRow, p planRow) (int64, error) {
	if c.InvoiceID == nil {
		return 0, nil
	}
	var linesRaw []byte
	if err := tx.QueryRow(ctx, `SELECT lines FROM platform_invoices WHERE id = $1`, *c.InvoiceID).Scan(&linesRaw); err != nil {
		return 0, err
	}
	var lines []Line
	_ = json.Unmarshal(linesRaw, &lines)
	var used, prorated int64
	for _, l := range lines {
		switch l.Kind {
		case "credit":
			used -= l.AmountMinor
		case "proration":
			prorated -= l.AmountMinor
		}
	}
	for used > 0 {
		var id uuid.UUID
		var left int64
		err := tx.QueryRow(ctx, `SELECT id, amount_minor - used_minor FROM billing_credits
			WHERE org_id = $1 AND currency = $2 AND (store_id IS NULL OR store_id = $3) AND used_minor < amount_minor AND (expires_at IS NULL OR expires_at > $4)
			ORDER BY expires_at NULLS LAST, created_at LIMIT 1 FOR UPDATE`, x.OrgID, c.Currency, x.StoreID, s.clock.Now()).Scan(&id, &left)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, err
		}
		take := min(left, used)
		if _, err := tx.Exec(ctx, `UPDATE billing_credits SET used_minor = used_minor + $2 WHERE id = $1`, id, take); err != nil {
			return 0, err
		}
		used -= take
	}
	// Unused time on the old plan beyond what this payment could take.
	if c.Kind != "change_plan" || !x.paidThrough(s.clock.Now()) {
		return 0, nil
	}
	leftover := Unused(x.PriceMinor, x.PeriodStart, x.PeriodEnd, s.clock.Now()) - prorated
	if leftover <= 0 {
		return 0, nil
	}
	if x.OrgID == uuid.Nil { // credits belong to an organization
		s.log.WarnContext(ctx, "billing: unused time not kept (store has no organization)", slog.String("store_id", x.StoreID.String()), slog.Int64("minor", leftover))
		return 0, nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO billing_credits (id, org_id, store_id, amount_minor, currency, reason, created_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'billing', $7)`, ids.New(), x.OrgID, x.StoreID, leftover, c.Currency,
		fmt.Sprintf("Unused time on the %s plan (moved to %s)", x.PlanName, p.Name), s.clock.Now())
	return leftover, err
}

// cancelReplaced stops the recurring subscription a new one replaced; the
// billing cycle retries if the gateway is unreachable.
func (s *Service) cancelReplaced(ctx context.Context, checkoutID uuid.UUID, ref string) {
	gw := s.gateway(ctx)
	if gw == nil {
		return
	}
	if err := gw.CancelRecurring(ctx, ref); err != nil {
		s.log.WarnContext(ctx, "billing: cancelling the replaced recurring subscription failed", slog.String("ref", ref), slog.Any("error", err))
		return
	}
	_, _ = s.pool.Exec(ctx, `UPDATE billing_checkouts SET replaced_cancelled_at = $2 WHERE id = $1`, checkoutID, s.clock.Now())
}

// ---------- cancel, resume, card ----------

// Cancel ends the subscription at the end of the paid period: the gateway
// stops charging before the next date, and the store closes then (it can
// be resumed until the gateway is told).
func (s *Service) Cancel(ctx context.Context, storeID uuid.UUID, actor string) error {
	var end time.Time
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		x, err := s.loadSub(ctx, tx, storeID, true)
		if err != nil {
			return err
		}
		if x.Development {
			return ErrDevelopmentStore
		}
		if x.CancelRequestedAt != nil || x.Status == "cancelled" {
			return nil
		}
		end = x.PeriodEnd
		if x.Status == "trialing" && x.TrialEndsAt != nil {
			end = *x.TrialEndsAt
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET cancel_requested_at = $2, cancel_at_period_end = true, version = version + 1 WHERE id = $1`, x.ID, s.clock.Now()); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "cancel_requested", actor, map[string]any{"ends_at": end})
	})
	if err == nil {
		s.notify(ctx, storeID, "billing_subscription_cancelled", map[string]string{"date": end.In(doha).Format("2 January 2006"), "event": end.Format(time.RFC3339)})
	}
	return err
}

// Resume undoes a cancellation while the gateway still charges the card.
func (s *Service) Resume(ctx context.Context, storeID uuid.UUID, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		x, err := s.loadSub(ctx, tx, storeID, true)
		if err != nil {
			return err
		}
		if x.CancelRequestedAt == nil {
			return nil
		}
		if x.GatewayCancelledAt != nil || x.Status == "cancelled" {
			return errs.Conflict("resume_needs_payment", "Your subscription has already stopped. Choose a plan to subscribe again.")
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET cancel_requested_at = NULL, cancel_at_period_end = false, version = version + 1 WHERE id = $1`, x.ID); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "cancel_withdrawn", actor, nil)
	})
}

// UpdateCard opens the gateway's page to put the subscription on a new card.
func (s *Service) UpdateCard(ctx context.Context, storeID uuid.UUID, actor string) (string, error) {
	gw := s.gateway(ctx)
	if gw == nil {
		return "", ErrBillingUnavailable
	}
	var x sub
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		x, err = s.loadSub(ctx, tx, storeID, false)
		return err
	})
	if err != nil {
		return "", err
	}
	if x.GatewayRef == nil || x.GatewayCancelledAt != nil {
		return "", errs.Conflict("no_card", "There's no card on this subscription. Choose a plan to add one.")
	}
	cust, err := s.customer(ctx, x)
	if err != nil {
		return "", err
	}
	url, err := gw.UpdateCard(ctx, *x.GatewayRef, cust)
	if err != nil {
		return "", errs.Unavailable("gateway_error", "The card page couldn't be opened. Try again in a moment.", err)
	}
	_ = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.event(ctx, tx, storeID, "card_update_started", actor, nil)
	})
	return url, nil
}
