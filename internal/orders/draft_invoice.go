package orders

// Payment links for draft orders (specs 13 §4 "send invoice … share payment
// link via copy (for WhatsApp)"; specs-v2/58 payment link). A draft gets a
// private link (/invoices/<token>, a hosted page in checkout); the buyer
// pays it online and the draft becomes a paid order. "Send invoice" emails
// the link (and sends it on WhatsApp when the store's number is connected).

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/storelinks"
)

var (
	ErrDraftNoContact = errs.Invalid("no_contact", "Add the customer's email or phone number first.", errs.FieldError{Field: "email", Code: "required"})
	ErrDraftEmpty     = errs.Invalid("empty_draft", "Add at least one item first.")
	ErrDraftFree      = errs.Invalid("nothing_to_pay", "This draft's total is zero: complete it instead.")
)

func newInvoiceToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "inv_" + base64.RawURLEncoding.EncodeToString(b)
}

func (s *Service) invoiceURL(ctx context.Context, token string) string {
	if s.cfg.StorefrontURL == nil {
		return "/invoices/" + token
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle)).DraftInvoice(token)
}

// paymentLink makes (once) the draft's payment link, in tx.
func (s *Service) paymentLink(ctx context.Context, tx db.TenantTx, d draftRow) (string, error) {
	if d.status == "completed" {
		return "", ErrDraftCompleted
	}
	if len(d.in.Lines) == 0 {
		return "", ErrDraftEmpty
	}
	p, err := s.priceDraft(ctx, tx, d.currency, d.in)
	if err != nil {
		return "", err
	}
	if p.total <= 0 {
		return "", ErrDraftFree
	}
	if d.invoiceTok != nil {
		return *d.invoiceTok, nil
	}
	tok := newInvoiceToken()
	_, err = tx.Exec(ctx, `UPDATE draft_orders SET invoice_token = $2, version = version + 1 WHERE id = $1`, d.id, tok)
	return tok, err
}

// DraftPaymentLink returns the draft's payment link (made on first use), to
// copy and share (e.g. in a WhatsApp chat).
func (s *Service) DraftPaymentLink(ctx context.Context, id uuid.UUID) (DraftOrder, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return DraftOrder{}, err
	}
	var out DraftOrder
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		fresh := d.invoiceTok == nil
		if _, err := s.paymentLink(ctx, tx, d); err != nil {
			return err
		}
		action := "draft_order.payment_link_copied"
		if fresh {
			action = "draft_order.payment_link_created"
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "draft_order", ResourceID: id.String()}); err != nil {
			return err
		}
		if d, err = loadDraft(ctx, tx, id, false); err != nil {
			return err
		}
		out, err = s.draftView(ctx, tx, d)
		return err
	})
	return out, err
}

// SendInvoiceInput: an optional message above the link.
type SendInvoiceInput struct {
	Message string `json:"message"`
}

// SendDraftInvoice emails the buyer the payment link (and sends it on
// WhatsApp when the store's number is connected and they gave a phone).
func (s *Service) SendDraftInvoice(ctx context.Context, id uuid.UUID, in SendInvoiceInput) (DraftOrder, error) {
	if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
		return DraftOrder{}, err
	}
	in.Message = strings.TrimSpace(in.Message)
	if len([]rune(in.Message)) > 1000 {
		return DraftOrder{}, fieldErr("message", "too_long", "The message is at most 1,000 characters.")
	}
	var out DraftOrder
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		d, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.email == "" && d.phone == "" {
			return ErrDraftNoContact
		}
		tok, err := s.paymentLink(ctx, tx, d)
		if err != nil {
			return err
		}
		p, err := s.priceDraft(ctx, tx, d.currency, d.in)
		if err != nil {
			return err
		}
		now := time.Now()
		if _, err := tx.Exec(ctx, `UPDATE draft_orders SET status = 'invoice_sent', invoice_sent_at = $2 WHERE id = $1`, d.id, now); err != nil {
			return err
		}
		name := ""
		for _, a := range []*address.Address{d.in.BillingAddress, d.in.ShippingAddress} {
			if a != nil && a.FirstName != "" {
				name = a.FirstName
				break
			}
		}
		locale := current(ctx).PrimaryLocale
		if d.customerID != nil {
			var cl string
			if err := tx.QueryRow(ctx, `SELECT locale FROM customers WHERE id = $1`, *d.customerID).Scan(&cl); err == nil && cl != "" {
				locale = cl
			}
		}
		dname := fmt.Sprintf("#D%d", d.number)
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "draft_invoice", To: d.email, Phone: d.phone, Name: name, Locale: locale,
			EventID: "draft_invoice:" + d.id.String() + ":" + now.UTC().Format(time.RFC3339Nano), RelatedType: "draft_order", RelatedID: d.id.String(),
			Link: s.invoiceURL(ctx, tok), ButtonPath: "invoices/" + tok,
			Vars: map[string]string{"order": dname, "total": display(p.total, d.currency), "message": in.Message}}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "draft_order.invoice_sent", ResourceType: "draft_order", ResourceID: id.String(),
			Metadata: map[string]any{"email": d.email != "", "phone": d.phone != ""}}); err != nil {
			return err
		}
		if d, err = loadDraft(ctx, tx, id, false); err != nil {
			return err
		}
		out, err = s.draftView(ctx, tx, d)
		return err
	})
	return out, err
}

// InvoiceDraft is what the payment page shows (checkout renders it).
type (
	InvoiceDraft = checkout.DraftInvoice
	InvoiceLine  = checkout.DraftInvoiceLine
)

// InvoiceByToken loads a draft's payment page by its link (storefront: the
// store comes from the request).
func (s *Service) InvoiceByToken(ctx context.Context, tx db.TenantTx, token string) (InvoiceDraft, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM draft_orders WHERE invoice_token = $1`, token).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return InvoiceDraft{}, ErrDraftNotFound
	}
	if err != nil {
		return InvoiceDraft{}, err
	}
	d, err := loadDraft(ctx, tx, id, false)
	if err != nil {
		return InvoiceDraft{}, err
	}
	out := InvoiceDraft{ID: d.id, Name: fmt.Sprintf("#D%d", d.number), Status: d.status, Currency: d.currency, Email: d.email, Phone: d.phone,
		Address: d.in.BillingAddress, ShipTo: d.in.ShippingAddress, Note: d.in.Note}
	if out.Address == nil {
		out.Address = d.in.ShippingAddress
	}
	if d.orderID != nil {
		out.OrderName = s.OrderName(ctx, tx, *d.orderID)
		_ = tx.QueryRow(ctx, `SELECT token FROM orders WHERE id = $1`, *d.orderID).Scan(&out.OrderToken)
		return out, nil
	}
	p, err := s.priceDraft(ctx, tx, d.currency, d.in)
	if err != nil {
		return InvoiceDraft{}, err
	}
	for _, l := range p.lines {
		il := InvoiceLine{Title: l.title, Quantity: l.in.Quantity, Total: l.price*l.in.Quantity - l.lineDisc}
		if v := l.variant; v != nil {
			il.VariantTitle, il.Image = v.VariantTitle, v.Image
		}
		out.Lines = append(out.Lines, il)
	}
	out.Subtotal, out.Discount, out.Shipping, out.Tax, out.Taxes, out.Total = p.subtotal, p.orderDiscount, p.shipping, p.tax, p.taxesIncluded, p.total
	return out, nil
}

// DraftPayment is a payment taken online for a draft's payment link.
type DraftPayment struct {
	Provider  string // skipcash, tap…
	Method    string // card | pay_later
	Status    string // paid | authorized
	Amount    int64
	AttemptID uuid.UUID
	Reference string
	Test      bool
}

// PayDraftIn turns a paid draft into an order (payments, in its
// transaction; once: a second call returns the same order).
//
// The amount check compares the draft's current total with what was paid.
func (s *Service) PayDraftIn(ctx context.Context, tx db.TenantTx, draftID uuid.UUID, pay DraftPayment) (uuid.UUID, error) {
	d, err := loadDraft(ctx, tx, draftID, true)
	if err != nil {
		return uuid.Nil, err
	}
	if d.orderID != nil {
		// Completed by hand meanwhile: the online payment is extra.
		note := "A " + display(pay.Amount, d.currency) + " payment (" + pay.Provider + ") was also taken online from the draft's payment link " +
			"after the order was created. Refund it if it's a duplicate."
		return *d.orderID, s.TimelineIn(ctx, tx, *d.orderID, "payment_check", note, nil)
	}
	p, err := s.priceDraft(ctx, tx, d.currency, d.in)
	if err != nil {
		return uuid.Nil, err
	}
	pl := placement{in: d.in, currency: d.currency, customerID: d.customerID, draftID: &d.id, source: "draft", method: pay.Method,
		provider: pay.Provider, idempotency: "draft:" + d.id.String(), attemptID: &pay.AttemptID, gatewayRef: pay.Reference, test: pay.Test,
		paidEvent: "A " + display(pay.Amount, d.currency) + " payment was processed online from the payment link."}
	note := ""
	switch {
	case p.total != pay.Amount:
		// The draft changed after the buyer started paying: the order keeps
		// the draft's prices and the payment is checked by hand.
		pl.pending = true
		note = "The buyer paid " + display(pay.Amount, d.currency) + " online from the payment link, but the draft's total is now " +
			display(p.total, d.currency) + ". Check the payment before fulfilling."
	case pay.Status != "paid":
		pl.pending = true
		note = "The buyer's " + display(pay.Amount, d.currency) + " payment from the payment link is authorized, not yet captured."
	}
	orderID, err := s.place(ctx, tx, pl)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE draft_orders SET status = 'completed', order_id = $2, completed_at = now(), version = version + 1 WHERE id = $1`,
		d.id, orderID); err != nil {
		return uuid.Nil, err
	}
	if note != "" {
		if err := s.TimelineIn(ctx, tx, orderID, "payment_check", note, nil); err != nil {
			return uuid.Nil, err
		}
	}
	if err := audit.Write(audit.WithActor(ctx, audit.Actor{Type: "system", Name: "Payment link"}), tx, audit.Entry{Action: "draft_order.paid",
		ResourceType: "draft_order", ResourceID: d.id.String(), Metadata: map[string]any{"order_id": orderID, "provider": pay.Provider}}); err != nil {
		return uuid.Nil, err
	}
	return orderID, nil
}
