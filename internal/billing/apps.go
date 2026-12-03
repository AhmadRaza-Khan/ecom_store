package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// The apps bill (specs-v2/43 §6): what a store's apps charged in a month —
// plans, usage and one-time charges the merchant approved — on one platform
// invoice of kind "apps". The gateway's recurring charge is a fixed amount
// (the plan), so the apps bill is issued open and the merchant pays it on
// the gateway's page from Settings › Billing (PayInvoice), or ops marks it
// paid. Each app line carries the partner app's id (Line.Ref) so the
// developer's share is booked when the bill is paid (OnInvoicePaid).

// AppsDueDays: an apps bill is due this long after it's issued.
const AppsDueDays = 14

// InvoicePaid is told about a paid invoice of a kind, in the transaction
// that marks it paid (sooquna_platform).
type InvoicePaid func(ctx context.Context, tx pgx.Tx, inv PaidInvoice) error

// PaidInvoice: a paid invoice and its lines.
type PaidInvoice struct {
	ID, StoreID uuid.UUID
	Kind        string
	Currency    string
	Lines       []Line
	PaidAt      time.Time
}

var invoicePaidHandlers sync.Map // kind → InvoicePaid

// OnInvoicePaid registers what happens when an invoice of kind is paid.
func (s *Service) OnInvoicePaid(kind string, fn InvoicePaid) { invoicePaidHandlers.Store(kind, fn) }

func (s *Service) invoicePaid(ctx context.Context, tx pgx.Tx, invoiceID uuid.UUID) error {
	var inv PaidInvoice
	var raw []byte
	var paidAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT id, store_id, kind, currency, lines, paid_at FROM platform_invoices WHERE id = $1`, invoiceID).
		Scan(&inv.ID, &inv.StoreID, &inv.Kind, &inv.Currency, &raw, &paidAt); err != nil {
		return err
	}
	fn, ok := invoicePaidHandlers.Load(inv.Kind)
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, &inv.Lines); err != nil {
		return err
	}
	if paidAt != nil {
		inv.PaidAt = *paidAt
	}
	return fn.(InvoicePaid)(ctx, tx, inv)
}

// AppsBill is a month of a store's app charges.
type AppsBill struct {
	StoreID     uuid.UUID
	PeriodStart time.Time
	PeriodEnd   time.Time
	Currency    string
	Lines       []Line // kind "app", Ref = the partner app's id; positive amounts
}

// IssueAppsBill issues the store's apps bill for a period, open and due in
// AppsDueDays, in tx (sooquna_platform) so the caller marks what it billed
// in the same transaction. Nothing is issued for an empty bill. A period
// already billed returns ErrAppsBilled.
func (s *Service) IssueAppsBill(ctx context.Context, tx pgx.Tx, b AppsBill) (uuid.UUID, string, error) {
	var subtotal int64
	lines := make([]Line, 0, len(b.Lines)+1)
	for _, l := range b.Lines {
		if l.AmountMinor <= 0 {
			continue
		}
		l.Kind = "app"
		subtotal += l.AmountMinor
		lines = append(lines, l)
	}
	if subtotal <= 0 {
		return uuid.Nil, "", nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_invoices WHERE store_id = $1 AND kind = 'apps' AND period_start = $2)`,
		b.StoreID, b.PeriodStart).Scan(&exists); err != nil {
		return uuid.Nil, "", err
	}
	if exists {
		return uuid.Nil, "", ErrAppsBilled
	}
	x, err := s.loadSub(ctx, tx, b.StoreID, false)
	if err != nil {
		return uuid.Nil, "", err
	}
	t := tax(subtotal, s.cfg.TaxRateBP)
	if t > 0 {
		lines = append(lines, Line{Description: "Tax", Kind: "tax", Quantity: 1, UnitMinor: t, AmountMinor: t})
	}
	id := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO platform_invoices (id, org_id, store_id, subscription_id, kind, period_start, period_end, currency,
		lines, subtotal_minor, tax_minor, total_minor, status, created_by, created_at)
		VALUES ($1, $2, $3, $4, 'apps', $5, $6, $7, $8, $9, $10, $11, 'draft', 'apps', $12)`,
		id, org(x.OrgID), b.StoreID, x.ID, b.PeriodStart, b.PeriodEnd, b.Currency, mustJSON(lines), subtotal, t, subtotal+t, s.clock.Now()); err != nil {
		return uuid.Nil, "", err
	}
	due := s.clock.Now().AddDate(0, 0, AppsDueDays)
	number, err := s.issue(ctx, tx, id, "open", &due)
	if err != nil {
		return uuid.Nil, "", err
	}
	if err := s.event(ctx, tx, b.StoreID, "apps_bill_issued", "", map[string]any{"invoice": number, "amount_minor": subtotal + t}); err != nil {
		return uuid.Nil, "", err
	}
	return id, number, nil
}

// ErrAppsBilled: the store's apps were already billed for that month.
var ErrAppsBilled = errors.New("billing: apps already billed for the period")

// NotifyAppsBill tells the store's owner about a new apps bill (after commit).
func (s *Service) NotifyAppsBill(ctx context.Context, storeID uuid.UUID, number string, totalMinor int64, currency string, due time.Time) {
	s.notify(ctx, storeID, "billing_apps_bill", map[string]string{"invoice": number, "amount": money(totalMinor, currency),
		"date": due.In(doha).Format("2 Jan 2006"), "event": number})
}

// OverdueAppsBills counts a store's apps bills unpaid past their due date
// by more than grace.
func (s *Service) OverdueAppsBills(ctx context.Context, storeID uuid.UUID, grace time.Duration) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM platform_invoices WHERE store_id = $1 AND kind = 'apps' AND status = 'open' AND due_at < $2`,
		storeID, s.clock.Now().Add(-grace)).Scan(&n)
	return n, err
}

var errNotPayable = errs.Conflict("invoice_not_payable", "Only an open apps or manual invoice can be paid here.")

// PayInvoice opens the gateway's page to pay an open apps (or manual)
// invoice. Paying it marks the invoice paid (applyPurchasePaid).
func (s *Service) PayInvoice(ctx context.Context, storeID, userID, invoiceID uuid.UUID, returnURL string) (Checkout, error) {
	gw := s.gateway(ctx)
	if gw == nil {
		return Checkout{}, ErrBillingUnavailable
	}
	var x sub
	var number, currency string
	var total int64
	co := Checkout{ID: ids.New(), Kind: "purchase", Status: "pending"}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var kind, status string
		var n *string
		err := tx.QueryRow(ctx, `SELECT kind, status::text, number, currency, total_minor - refunded_minor FROM platform_invoices WHERE id = $1 AND store_id = $2 FOR UPDATE`,
			invoiceID, storeID).Scan(&kind, &status, &n, &currency, &total)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvoiceNotFound
		}
		if err != nil {
			return err
		}
		if status != "open" || (kind != "apps" && kind != "manual") || total <= 0 {
			return errNotPayable
		}
		number = str(n)
		if x, err = s.loadSub(ctx, tx, storeID, false); err != nil {
			return err
		}
		co.Currency, co.FirstMinor = currency, total
		_, err = tx.Exec(ctx, `INSERT INTO billing_checkouts (id, store_id, org_id, subscription_id, invoice_id, kind, purpose, purpose_ref, gateway,
			amount_minor, first_amount_minor, currency, created_by, created_at) VALUES ($1, $2, $3, $4, $5, 'purchase', 'invoice', $5, $6, $7, $7, $8, $9, $10)`,
			co.ID, storeID, org(x.OrgID), x.ID, invoiceID, gw.Name(), total, currency, userID, s.clock.Now())
		return err
	})
	if err != nil {
		return Checkout{}, err
	}
	cust, err := s.customer(ctx, x)
	if err != nil {
		return Checkout{}, err
	}
	sep := "?"
	if strings.Contains(returnURL, "?") {
		sep = "&"
	}
	ref, payURL, err := gw.StartPayment(ctx, PaymentRequest{Reference: co.ID.String(), AmountMinor: total, Currency: currency, Customer: cust,
		Description: fmt.Sprintf("Sooquna invoice %s", number), ReturnURL: returnURL + sep + "checkout=" + co.ID.String()})
	if err != nil {
		_, _ = s.pool.Exec(ctx, `UPDATE billing_checkouts SET status = 'failed', failure_reason = $2, completed_at = now() WHERE id = $1`, co.ID, err.Error())
		return Checkout{}, errs.Unavailable("gateway_error", "The payment page couldn't be opened. Try again in a moment.", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE billing_checkouts SET gateway_ref = $2, pay_url = $3 WHERE id = $1`, co.ID, ref, payURL); err != nil {
		return Checkout{}, err
	}
	co.PayURL = payURL
	return co, nil
}

// applyInvoicePaid: a payment of an open invoice went through (in the
// checkout's transaction). A second payment of an invoice already paid is
// recorded for ops to refund.
func (s *Service) applyInvoicePaid(ctx context.Context, tx pgx.Tx, c checkoutRow, invoiceID uuid.UUID, pay GatewayPayment) (string, error) {
	var status string
	var number *string
	var orgID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT status::text, number, org_id FROM platform_invoices WHERE id = $1 FOR UPDATE`, invoiceID).Scan(&status, &number, &orgID); err != nil {
		return "", err
	}
	var o uuid.UUID
	if orgID != nil {
		o = *orgID
	}
	if status != "open" {
		return str(number), s.recordOrphan(ctx, tx, pay)
	}
	now := s.clock.Now()
	if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET status = 'paid', paid_at = $2, next_attempt_at = NULL WHERE id = $1`, invoiceID, now); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status,
		card_brand, card_last4, raw) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'paid', nullif($9, ''), nullif($10, ''), $11)
		ON CONFLICT (gateway, ref, kind) DO NOTHING`, ids.New(), invoiceID, c.StoreID, org(o), c.Gateway, pay.Ref, cmpAmount(pay.AmountMinor, c.First),
		c.Currency, pay.CardBrand, pay.CardLast4, mustJSON(pay.Raw)); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE billing_checkouts SET status = 'paid', completed_at = $2 WHERE id = $1`, c.ID, now); err != nil {
		return "", err
	}
	if err := s.invoicePaid(ctx, tx, invoiceID); err != nil {
		return "", err
	}
	return str(number), s.event(ctx, tx, c.StoreID, "invoice_paid", "", map[string]any{"invoice": str(number), "amount_minor": c.First})
}
