package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// One-off purchases (specs-v2/47 §3: a theme from the theme store): a
// store pays once on the gateway's page, gets an invoice, and the module
// that sold it is told inside the same transaction.

// Purchase describes what a store buys.
type Purchase struct {
	Purpose     string    // "theme"
	Ref         uuid.UUID // what (the theme listing)
	Description string    // the invoice line
	AmountMinor int64     // before tax
	Currency    string
	ReturnURL   string // the admin page to come back to (?checkout=<id> is added)
}

// PurchasePaid is told about a paid purchase, in the transaction that issues
// its invoice (sooquna_platform). An error rolls the payment back to be
// applied again later.
type PurchasePaid func(ctx context.Context, tx pgx.Tx, p PaidPurchase) error

// PaidPurchase: what was paid.
type PaidPurchase struct {
	StoreID, OrgID, Ref, InvoiceID, CheckoutID uuid.UUID
	Purpose                                    string
	SubtotalMinor, TotalMinor                  int64
	Currency                                   string
}

var purchaseHandlers sync.Map // purpose → PurchasePaid

// OnPurchase registers what happens when a purchase of purpose is paid.
func (s *Service) OnPurchase(purpose string, fn PurchasePaid) { purchaseHandlers.Store(purpose, fn) }

// PaymentRequest is a one-off payment on the gateway's page.
type PaymentRequest struct {
	Reference   string // ours (the checkout id): comes back on the payment
	AmountMinor int64
	Currency    string
	Customer    Customer
	ReturnURL   string
	Description string
}

// errPurchase: applyCheckoutPaid hands one-off purchases to applyPurchasePaid.
var errPurchase = errors.New("billing: a purchase checkout")

var ErrFreePurchase = errs.Invalid("free_purchase", "This is free: nothing to pay.")

// StartPurchase opens the gateway's page to pay for p.
func (s *Service) StartPurchase(ctx context.Context, storeID, userID uuid.UUID, p Purchase) (Checkout, error) {
	gw := s.gateway(ctx)
	if gw == nil {
		return Checkout{}, ErrBillingUnavailable
	}
	if p.AmountMinor <= 0 {
		return Checkout{}, ErrFreePurchase
	}
	if _, ok := purchaseHandlers.Load(p.Purpose); !ok {
		return Checkout{}, fmt.Errorf("billing: nothing handles %q purchases", p.Purpose)
	}
	var x sub
	co := Checkout{ID: ids.New(), Kind: "purchase", Status: "pending", Currency: p.Currency}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if x, err = s.loadSub(ctx, tx, storeID, false); err != nil {
			return err
		}
		lines := []Line{{Description: p.Description, Kind: "purchase", Quantity: 1, UnitMinor: p.AmountMinor, AmountMinor: p.AmountMinor}}
		t := tax(p.AmountMinor, s.cfg.TaxRateBP)
		if t > 0 {
			lines = append(lines, Line{Description: "Tax", Kind: "tax", Quantity: 1, UnitMinor: t, AmountMinor: t})
		}
		co.FirstMinor = p.AmountMinor + t
		inv := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO platform_invoices (id, org_id, store_id, subscription_id, kind, currency, lines, subtotal_minor,
			tax_minor, total_minor, status, created_by, created_at) VALUES ($1, $2, $3, $4, 'purchase', $5, $6, $7, $8, $9, 'draft', $10, $11)`,
			inv, org(x.OrgID), storeID, x.ID, p.Currency, mustJSON(lines), p.AmountMinor, t, co.FirstMinor, userID.String(), s.clock.Now()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO billing_checkouts (id, store_id, org_id, subscription_id, invoice_id, kind, purpose, purpose_ref, gateway,
			amount_minor, first_amount_minor, currency, created_by, created_at) VALUES ($1, $2, $3, $4, $5, 'purchase', $6, $7, $8, $9, $9, $10, $11, $12)`,
			co.ID, storeID, org(x.OrgID), x.ID, inv, p.Purpose, p.Ref, gw.Name(), co.FirstMinor, p.Currency, userID, s.clock.Now())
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
	if strings.Contains(p.ReturnURL, "?") {
		sep = "&"
	}
	ref, payURL, err := gw.StartPayment(ctx, PaymentRequest{Reference: co.ID.String(), AmountMinor: co.FirstMinor, Currency: p.Currency,
		Customer: cust, Description: p.Description, ReturnURL: p.ReturnURL + sep + "checkout=" + co.ID.String()})
	if err != nil {
		_, _ = s.pool.Exec(ctx, `UPDATE billing_checkouts SET status = 'failed', failure_reason = $2, completed_at = now() WHERE id = $1`, co.ID, err.Error())
		s.log.WarnContext(ctx, "billing: gateway refused the purchase", slog.String("store_id", storeID.String()), slog.Any("error", err))
		return Checkout{}, errs.Unavailable("gateway_error", "The payment page couldn't be opened. Try again in a moment.", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE billing_checkouts SET gateway_ref = $2, pay_url = $3 WHERE id = $1`, co.ID, ref, payURL); err != nil {
		return Checkout{}, err
	}
	co.PayURL = payURL
	return co, nil
}

// applyPurchasePaid: a purchase's payment went through. The invoice is
// issued paid and the seller is told. Idempotent.
func (s *Service) applyPurchasePaid(ctx context.Context, id uuid.UUID, pay GatewayPayment) error {
	now := s.clock.Now()
	var number, description string
	var c checkoutRow
	done := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if c, err = getCheckout(ctx, tx, id, true); err != nil {
			return err
		}
		if c.Status == "paid" {
			done = true
			return nil
		}
		var purpose string
		var ref, orgID *uuid.UUID
		var subtotal int64
		if err := tx.QueryRow(ctx, `SELECT c.purpose, c.purpose_ref, c.org_id, i.subtotal_minor, coalesce(i.lines->0->>'description', '')
			FROM billing_checkouts c JOIN platform_invoices i ON i.id = c.invoice_id WHERE c.id = $1`, id).
			Scan(&purpose, &ref, &orgID, &subtotal, &description); err != nil {
			return err
		}
		if purpose == "invoice" { // paying an open invoice (apps bill)
			number, err = s.applyInvoicePaid(ctx, tx, c, *c.InvoiceID, pay)
			description = "Invoice " + number
			return err
		}
		if pay.AmountMinor != 0 && pay.AmountMinor != c.First {
			if err := s.event(ctx, tx, c.StoreID, "amount_mismatch", "", map[string]any{"checkout_id": c.ID, "expected_minor": c.First, "paid_minor": pay.AmountMinor}); err != nil {
				return err
			}
		}
		if number, err = s.issue(ctx, tx, *c.InvoiceID, "paid", nil); err != nil {
			return err
		}
		var o uuid.UUID
		if orgID != nil {
			o = *orgID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status,
			card_brand, card_last4, raw) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'paid', nullif($9, ''), nullif($10, ''), $11)
			ON CONFLICT (gateway, ref, kind) DO NOTHING`, ids.New(), c.InvoiceID, c.StoreID, org(o), c.Gateway, pay.Ref, cmpAmount(pay.AmountMinor, c.First),
			c.Currency, pay.CardBrand, pay.CardLast4, mustJSON(pay.Raw)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE billing_checkouts SET status = 'paid', completed_at = $2 WHERE id = $1`, c.ID, now); err != nil {
			return err
		}
		fn, ok := purchaseHandlers.Load(purpose)
		if !ok || ref == nil {
			return fmt.Errorf("billing: nothing handles %q purchases", purpose)
		}
		if err := fn.(PurchasePaid)(ctx, tx, PaidPurchase{StoreID: c.StoreID, OrgID: o, Ref: *ref, InvoiceID: *c.InvoiceID, CheckoutID: c.ID,
			Purpose: purpose, SubtotalMinor: subtotal, TotalMinor: c.First, Currency: c.Currency}); err != nil {
			return err
		}
		return s.event(ctx, tx, c.StoreID, "purchased", "", map[string]any{"purpose": purpose, "ref": ref, "invoice": number, "amount_minor": c.First,
			"currency": c.Currency})
	})
	if err != nil || done {
		return err
	}
	s.notify(ctx, c.StoreID, "billing_payment_succeeded", map[string]string{"amount": money(c.First, c.Currency), "invoice": number,
		"plan": description, "event": c.ID.String()})
	return nil
}

// RefundPurchase records that a purchase's money is owed back: the invoice
// shows it refunded, the partner's share is reversed, and a pending refund
// waits for ops to return the money from the gateway's portal (SkipCash has
// no refund API) and mark it paid (MarkRefundPaid).
func (s *Service) RefundPurchase(ctx context.Context, invoiceID uuid.UUID, reason, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var storeID uuid.UUID
		var orgID *uuid.UUID
		var status, currency string
		var total, refunded int64
		err := tx.QueryRow(ctx, `SELECT store_id, org_id, status::text, currency, total_minor, refunded_minor FROM platform_invoices
			WHERE id = $1 AND kind = 'purchase' FOR UPDATE`, invoiceID).Scan(&storeID, &orgID, &status, &currency, &total, &refunded)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvoiceNotFound
		}
		if err != nil {
			return err
		}
		left := total - refunded
		if status != "paid" || left <= 0 {
			return nil
		}
		var o uuid.UUID
		if orgID != nil {
			o = *orgID
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET refunded_minor = total_minor WHERE id = $1`, invoiceID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, kind, amount_minor, currency, status,
			failure_reason, created_by) VALUES ($1, $2, $3, $4, 'refund', $5, 'refund', $6, $7, 'pending', $8, $9)
			ON CONFLICT (gateway, ref, kind) DO NOTHING`, ids.New(), invoiceID, storeID, org(o), "purchase:"+invoiceID.String(), left, currency, reason, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE partner_earnings SET status = 'reversed' WHERE platform_invoice_id = $1 AND status IN ('accrued', 'payable')`, invoiceID); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "refund_requested", actor, map[string]any{"invoice_id": invoiceID, "amount_minor": left, "reason": reason})
	})
}

// PendingRefunds: refunds ops still has to pay back from the gateway's portal.
func (s *Service) PendingRefunds(ctx context.Context) ([]row, error) {
	return s.rows(ctx, `SELECT pp.id, pp.store_id, st.name AS store, st.handle::text AS store_handle, i.number AS invoice, pp.amount_minor, pp.currency,
		pp.failure_reason AS reason, pp.created_by, pp.created_at FROM platform_payments pp JOIN platform_invoices i ON i.id = pp.invoice_id
		JOIN stores st ON st.id = pp.store_id WHERE pp.kind = 'refund' AND pp.status = 'pending' ORDER BY pp.created_at`)
}

// MarkRefundPaid: ops returned the money (reference: the gateway's refund id).
func (s *Service) MarkRefundPaid(ctx context.Context, paymentID uuid.UUID, reference, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var storeID uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE platform_payments SET status = 'refunded', raw = raw || jsonb_build_object('reference', $2::text, 'by', $3::text)
			WHERE id = $1 AND kind = 'refund' AND status = 'pending' RETURNING store_id`, paymentID, reference, actor).Scan(&storeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("refund_not_found", "No pending refund with that id.")
		}
		if err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "refund_paid", actor, map[string]any{"payment_id": paymentID, "reference": reference})
	})
}
