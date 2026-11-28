package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/pricing"
)

// Post-purchase offers (specs-v2/61): an offer the buyer accepts after
// paying adds a line to the same order, with the offer's discount, through
// the edit engine (13 §3). While the offer is on screen the order
// confirmation waits (receipt_held_until), and so do the COD confirmation
// and the invoice: they go out once, with the final total.

// postPurchaseActor is who added the line (the audit log and timeline).
func postPurchaseActor(ctx context.Context, storeID uuid.UUID) context.Context {
	if _, ok := authz.FromContext(ctx); !ok {
		ctx = authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Post-purchase offer"})
	}
	return audit.WithActor(ctx, audit.Actor{Type: "system", Name: "post_purchase"})
}

// ReceiptHeld says whether the order's confirmation is waiting for an offer.
func (s *Service) ReceiptHeld(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) bool {
	var held bool
	_ = tx.QueryRow(ctx, `SELECT coalesce(receipt_held_until > now(), false) FROM orders WHERE id = $1`, orderID).Scan(&held)
	return held
}

// ReleaseReceipt sends the order confirmation that waited for an offer,
// with the order as it is now, once. Then "order.receipt_released" lets the
// COD confirmation and the invoice follow.
func (s *Service) ReleaseReceipt(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `UPDATE orders SET receipt_held_until = NULL WHERE id = $1 AND receipt_held_until IS NOT NULL`, orderID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	o, err := s.LoadSystem(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if o.State != "cancelled" {
		ph := buyerPhone(&o)
		if o.PaymentMethod == "cod" && s.codConfirm != nil && s.codConfirm(ctx, tx) {
			ph = ""
		}
		sum, err := s.orderSummary(ctx, tx, &o)
		if err != nil {
			return err
		}
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "order_confirmation", To: o.Email, Phone: ph, Name: buyerName(&o), Locale: o.Locale,
			EventID: "order_confirmation:" + orderID.String(), RelatedType: "order", RelatedID: orderID.String(), Link: o.StatusURL,
			ButtonPath: "orders/" + o.Token, Vars: map[string]string{"order": o.Name, "total": display(o.total, o.Currency)}, Summary: sum}); err != nil {
			return err
		}
	}
	return s.emit(ctx, tx, "order.receipt_released", orderID)
}

// orderSummary is the order table for buyer emails, from a placed order.
func (s *Service) orderSummary(ctx context.Context, tx db.TenantTx, o *Order) (*notify.Summary, error) {
	var subtotal, orderDisc, shipping, tax, fee, tip int64
	var included bool
	if err := tx.QueryRow(ctx, `SELECT subtotal, order_discount, total_shipping, total_tax, taxes_included, payment_fee, tip FROM orders WHERE id = $1`, o.ID).
		Scan(&subtotal, &orderDisc, &shipping, &tax, &included, &fee, &tip); err != nil {
		return nil, err
	}
	sum := &notify.Summary{}
	for _, l := range o.Lines {
		if l.Quantity <= 0 || l.ParentLineID != nil {
			continue
		}
		detail, amount := l.VariantTitle, l.price*l.Quantity-l.discount
		var parts []string
		for _, c := range o.Lines {
			if c.ParentLineID != nil && *c.ParentLineID == l.ID {
				amount += c.price*c.Quantity - c.discount
				parts = append(parts, fmt.Sprintf("%d × %s", c.Quantity, c.Title))
			}
		}
		if len(parts) > 0 {
			detail = strings.TrimPrefix(strings.TrimSpace(strings.Join(append([]string{detail}, parts...), " · ")), "· ")
		}
		sum.Lines = append(sum.Lines, notify.SummaryLine{Title: l.Title, Detail: detail, Quantity: int(l.Quantity),
			Amount: display(amount, o.Currency), Image: l.Image})
	}
	sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Subtotal", Amount: display(subtotal-orderDisc, o.Currency)})
	if o.DeliveryMethod != "none" {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Shipping", Amount: display(shipping, o.Currency)})
	}
	if tax > 0 && !included {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Taxes", Amount: display(tax, o.Currency)})
	}
	if fee > 0 {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Payment fee", Amount: display(fee, o.Currency)})
	}
	if tip > 0 {
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Tip", Amount: display(tip, o.Currency)})
	}
	sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Total", Amount: display(o.total, o.Currency), Strong: true})
	return sum, nil
}

// PostPurchaseAdd is an accepted offer's item.
type PostPurchaseAdd struct {
	OfferID      uuid.UUID
	OfferName    string
	VariantID    uuid.UUID
	Quantity     int64
	UnitDiscount int64 // minor units off each item (capped at its price)
}

// PostPurchaseResult is the order once the item is in, and what it added
// to the total (tax included).
type PostPurchaseResult struct {
	Order Order
	Added int64
	Line  uuid.UUID
}

var errPostPurchasePreview = errors.New("orders: post-purchase preview")

// ErrPostPurchaseClosed: the order can't take the item any more (cancelled,
// invoiced or being prepared).
var ErrPostPurchaseClosed = ErrOrderInvoiced

// PreviewPostPurchase works out what the item would add to the order
// (discount, tax), changing nothing.
func (s *Service) PreviewPostPurchase(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, in PostPurchaseAdd) (PostPurchaseResult, error) {
	sp, err := tx.PgxTx().Begin(ctx)
	if err != nil {
		return PostPurchaseResult{}, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	return s.addPostPurchase(ctx, tx, orderID, in, true)
}

// AddPostPurchase adds the item to the order for good (in the caller's
// transaction, which also takes the payment).
func (s *Service) AddPostPurchase(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, in PostPurchaseAdd) (PostPurchaseResult, error) {
	return s.addPostPurchase(ctx, tx, orderID, in, false)
}

func (s *Service) addPostPurchase(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, in PostPurchaseAdd, preview bool) (PostPurchaseResult, error) {
	ctx = postPurchaseActor(ctx, tx.StoreID())
	var res PostPurchaseResult
	if in.Quantity <= 0 {
		in.Quantity = 1
	}
	o, err := s.load(ctx, tx, orderID, true)
	if err != nil {
		return res, err
	}
	var closed bool
	if err := tx.QueryRow(ctx, `SELECT o.state = 'cancelled' OR o.fulfillment_status NOT IN ('unfulfilled', 'scheduled', 'on_hold')
		OR EXISTS (SELECT 1 FROM invoices i WHERE i.store_id = o.store_id AND i.order_id = o.id AND i.kind = 'invoice')
		FROM orders o WHERE o.id = $1`, orderID).Scan(&closed); err != nil {
		return res, err
	}
	if closed {
		return res, ErrPostPurchaseClosed
	}
	changes, err := s.addLines(ctx, tx, orderID, o, []EditAddLine{{VariantID: &in.VariantID, Quantity: in.Quantity}})
	if err != nil {
		return res, err
	}
	var price int64
	if err := tx.QueryRow(ctx, `SELECT id, price FROM order_lines WHERE order_id = $1 ORDER BY position DESC LIMIT 1`, orderID).Scan(&res.Line, &price); err != nil {
		return res, err
	}
	title := "Post-purchase offer"
	if in.UnitDiscount > 0 {
		off := min(in.UnitDiscount, price) * in.Quantity
		alloc, _ := json.Marshal([]checkout.DiscountAllocation{{Title: title, Class: pricing.ClassProduct, Amount: off}})
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET discount_allocations = $2 WHERE id = $1`, res.Line, alloc); err != nil {
			return res, err
		}
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT discount_applications FROM orders WHERE id = $1`, orderID).Scan(&raw); err != nil {
			return res, err
		}
		var apps []checkout.AppliedDiscount
		_ = json.Unmarshal(raw, &apps)
		apps = append(apps, checkout.AppliedDiscount{DiscountID: in.OfferID, Title: title, Class: pricing.ClassProduct, Type: "post_purchase", Amount: off})
		raw, _ = json.Marshal(apps)
		if _, err := tx.Exec(ctx, `UPDATE orders SET discount_applications = $2 WHERE id = $1`, orderID, raw); err != nil {
			return res, err
		}
	}
	if err := s.retax(ctx, tx, orderID); err != nil {
		return res, err
	}
	if err := refreshStatuses(ctx, tx, orderID); err != nil {
		return res, err
	}
	after, err := s.load(ctx, tx, orderID, false)
	if err != nil {
		return res, err
	}
	res.Order, res.Added = after, after.total-o.total
	if preview {
		return res, nil
	}
	msg := fmt.Sprintf("Added via post-purchase offer: %s.", joinChanges(changes))
	if in.OfferName != "" {
		msg = fmt.Sprintf("Added via post-purchase offer \"%s\": %s.", in.OfferName, joinChanges(changes))
	}
	meta := map[string]any{"changes": changes, "source": "post_purchase", "offer_id": in.OfferID.String()}
	if err := event(ctx, tx, orderID, "edited", msg, meta); err != nil {
		return res, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "order.edited", ResourceType: "order", ResourceID: orderID.String(), Metadata: meta}); err != nil {
		return res, err
	}
	if err := s.emitData(ctx, tx, "order.edited", orderID, map[string]any{"source": "post_purchase"}); err != nil {
		return res, err
	}
	if err := s.emit(ctx, tx, "order.updated", orderID); err != nil {
		return res, err
	}
	// The confirmation already went out (the offer outlived the hold):
	// the buyer gets the updated order instead.
	var held bool
	if err := tx.QueryRow(ctx, `SELECT receipt_held_until IS NOT NULL FROM orders WHERE id = $1`, orderID).Scan(&held); err != nil {
		return res, err
	}
	if !held {
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "order_edited", To: after.Email, Phone: buyerPhone(&after), Name: buyerName(&after),
			Locale: after.Locale, EventID: "order_edited:" + orderID.String() + ":" + itoa(after.total) + ":" + itoa(int64(after.Version)),
			RelatedType: "order", RelatedID: orderID.String(), Link: after.StatusURL, ButtonPath: "orders/" + after.Token,
			Vars: map[string]string{"order": after.Name, "total": display(after.total, after.Currency)}}); err != nil {
			return res, err
		}
	}
	return res, nil
}

// RecordPostPurchasePayment records the card charge for an accepted offer
// (once per offer view) and refreshes the payment status.
func (s *Service) RecordPostPurchasePayment(ctx context.Context, tx db.TenantTx, orderID, viewID uuid.UUID, p ChangePayment) error {
	ctx = postPurchaseActor(ctx, tx.StoreID())
	txnID := ids.New()
	tag, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
		gateway_ref, test, actor, idempotency_key) SELECT $1, $2, $3, 'sale', 'success', $4, $5, $6, currency, nullif($7, ''), $8, 'post_purchase', $9
		FROM orders WHERE id = $3 ON CONFLICT (store_id, idempotency_key) DO NOTHING`,
		tx.StoreID(), txnID, orderID, p.Provider, p.Method, p.Amount, p.Reference, p.Test, "post_purchase:"+viewID.String())
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET total_received = total_received + $2 WHERE id = $1`, orderID, p.Amount); err != nil {
		return err
	}
	if err := refreshStatuses(ctx, tx, orderID); err != nil {
		return err
	}
	var currency string
	_ = tx.QueryRow(ctx, `SELECT currency FROM orders WHERE id = $1`, orderID).Scan(&currency)
	if err := event(ctx, tx, orderID, "paid", "The customer paid "+display(p.Amount, currency)+" for a post-purchase offer.",
		map[string]any{"amount": decimal(p.Amount, currency)}); err != nil {
		return err
	}
	return s.emitData(ctx, tx, "order_transaction.created", orderID, map[string]any{"transaction_id": txnID})
}

// holdReceipt keeps the confirmation for an offer (CreateFromCheckout).
func holdReceipt(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, until time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE orders SET receipt_held_until = $2 WHERE id = $1`, orderID, until)
	return err
}
