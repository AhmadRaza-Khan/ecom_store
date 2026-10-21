package orders

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	ErrRefundTooLarge = errs.Invalid("refund_exceeds_available", "You can't refund more than the amount received.")
	ErrNothingRefund  = errs.Invalid("nothing_to_refund", "Choose items, shipping or an amount to refund.")
)

type RefundLineInput struct {
	LineID   uuid.UUID `json:"line_id"`
	Quantity int64     `json:"quantity"`
}

type RefundInput struct {
	Lines []RefundLineInput `json:"lines"`
	// Shipping to refund (decimal); "" means none.
	Shipping string `json:"shipping"`
	// Amount actually returned to the buyer (decimal); "" means the
	// suggested amount (Sooquna lets staff change it).
	Amount         string     `json:"amount"`
	Restock        bool       `json:"restock"`
	LocationID     *uuid.UUID `json:"location_id"` // where returned items go back (default: where they shipped from)
	Note           string     `json:"note"`
	NotifyCustomer bool       `json:"notify_customer"`
	IdempotencyKey string     `json:"idempotency_key"`
	// ToGiftCard refunds what the gift cards that paid don't take back as a
	// new gift card (store credit) instead of the original payment.
	ToGiftCard bool `json:"to_gift_card"`
}

type RefundCalcLine struct {
	LineID   uuid.UUID `json:"line_id"`
	Quantity int64     `json:"quantity"`
	Subtotal string    `json:"subtotal"`
	Tax      string    `json:"tax"`
}

// RefundCalc is the refund page's live summary (POST .../refunds/calculate).
type RefundCalc struct {
	Lines                                         []RefundCalcLine `json:"lines"`
	Subtotal                                      string           `json:"subtotal"`
	Tax                                           string           `json:"tax"`
	Shipping                                      string           `json:"shipping"`
	Suggested                                     string           `json:"suggested"`
	Available                                     string           `json:"available"`           // received − refunded
	ShippingRefundable                            string           `json:"shipping_refundable"` // shipping not yet refunded
	subtotal, tax, shipping, suggested, available int64
	lines                                         []calcLine
}

type calcLine struct {
	line          Line
	qty           int64
	subtotal, tax int64
}

func refundedShipping(o *Order) int64 {
	var n int64
	for _, r := range o.Refunds {
		v, _ := parseAmount("", r.Shipping, o.Currency)
		n += v
	}
	return n
}

// share is the exact part of total for units [from, from+q) of n: summing
// every unit's share gives back total, with no rounding drift.
func share(total, from, q, n int64) int64 {
	if n == 0 {
		return 0
	}
	return total*(from+q)/n - total*from/n
}

func (s *Service) calculate(o *Order, in RefundInput) (RefundCalc, error) {
	c := RefundCalc{Lines: []RefundCalcLine{}}
	byLine := map[uuid.UUID]Line{}
	for _, l := range o.Lines {
		byLine[l.ID] = l
	}
	seen := map[uuid.UUID]bool{}
	var lineTax int64
	for _, l := range o.Lines {
		lineTax += l.tax
	}
	for i, rl := range in.Lines {
		l, ok := byLine[rl.LineID]
		if !ok || seen[rl.LineID] {
			return c, fieldErr(fmt.Sprintf("lines[%d].line_id", i), "invalid", "This item isn't on the order.")
		}
		seen[rl.LineID] = true
		if rl.Quantity == 0 {
			continue
		}
		if rl.Quantity < 0 || rl.Quantity > l.Quantity-l.RefundedQuantity {
			return c, fieldErr(fmt.Sprintf("lines[%d].quantity", i), "too_many", fmt.Sprintf("Only %d can be refunded.", l.Quantity-l.RefundedQuantity))
		}
		net := l.price*l.Quantity - l.discount
		sub := share(net, l.RefundedQuantity, rl.Quantity, l.Quantity)
		tx := share(l.tax, l.RefundedQuantity, rl.Quantity, l.Quantity)
		c.lines = append(c.lines, calcLine{line: l, qty: rl.Quantity, subtotal: sub, tax: tx})
		c.Lines = append(c.Lines, RefundCalcLine{LineID: l.ID, Quantity: rl.Quantity, Subtotal: decimal(sub, o.Currency), Tax: decimal(tx, o.Currency)})
		c.subtotal += sub
		c.tax += tx
	}
	shipLeft := o.shippingAmt - refundedShipping(o)
	if in.Shipping != "" {
		v, err := parseAmount("shipping", in.Shipping, o.Currency)
		if err != nil {
			return c, err
		}
		if v > shipLeft {
			return c, fieldErr("shipping", "too_large", "That's more than the shipping left to refund ("+display(shipLeft, o.Currency)+").")
		}
		c.shipping = v
		// Tax charged on shipping (the part of the order's tax not on lines).
		if shipTax := o.tax - lineTax; shipTax > 0 && o.shippingAmt > 0 {
			c.tax += shipTax * v / o.shippingAmt
		}
	}
	c.available = max(o.received-o.refunded, 0)
	c.suggested = c.subtotal + c.shipping
	if !o.TaxesIncluded {
		c.suggested += c.tax
	}
	c.suggested = min(c.suggested, c.available)
	c.Subtotal, c.Tax, c.Shipping = decimal(c.subtotal, o.Currency), decimal(c.tax, o.Currency), decimal(c.shipping, o.Currency)
	c.Suggested, c.Available, c.ShippingRefundable = decimal(c.suggested, o.Currency), decimal(c.available, o.Currency), decimal(shipLeft, o.Currency)
	return c, nil
}

// CalculateRefund is the dry run behind the refund page.
func (s *Service) CalculateRefund(ctx context.Context, orderID uuid.UUID, in RefundInput) (RefundCalc, error) {
	if err := authz.Require(ctx, authz.OrdersRefund); err != nil {
		return RefundCalc{}, err
	}
	var c RefundCalc
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.load(ctx, tx, orderID, false)
		if err != nil {
			return err
		}
		c, err = s.calculate(&o, in)
		return err
	})
	return c, err
}

// CreateRefund refunds items, shipping and/or an amount, restocking items
// if asked. Gateway refunds are recorded as manual: the merchant returns
// card payments in the gateway's portal (automatic refunds come later).
func (s *Service) CreateRefund(ctx context.Context, orderID uuid.UUID, in RefundInput) (Order, error) {
	return s.mutate(ctx, authz.OrdersRefund, orderID, nil, func(tx db.TenantTx, o *Order) error {
		if err := s.refund(ctx, tx, o, in); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	})
}

func (s *Service) refund(ctx context.Context, tx db.TenantTx, o *Order, in RefundInput) error {
	if in.IdempotencyKey != "" {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM refunds WHERE idempotency_key = $1`, in.IdempotencyKey).Scan(&id)
		if err == nil { // a retry: the refund already happened
			return audit.Write(ctx, tx, audit.Entry{Action: "order.refund_retried", ResourceType: "order", ResourceID: o.ID.String(),
				Metadata: map[string]any{"refund_id": id}})
		}
		if !noRows(err) {
			return err
		}
	}
	c, err := s.calculate(o, in)
	if err != nil {
		return err
	}
	amount := c.suggested
	if in.Amount != "" {
		if amount, err = parseAmount("amount", in.Amount, o.Currency); err != nil {
			return err
		}
	}
	if amount > c.available {
		return ErrRefundTooLarge
	}
	if len(c.lines) == 0 && amount == 0 && c.shipping == 0 {
		return ErrNothingRefund
	}
	if in.LocationID != nil {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM locations WHERE id = $1)`, *in.LocationID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return fieldErr("location_id", "invalid", "Choose a location.")
		}
	}
	id := ids.New()
	var key *string
	if in.IdempotencyKey != "" {
		key = &in.IdempotencyKey
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refunds (store_id, id, order_id, note, amount, shipping_amount, restock, created_by, idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, tx.StoreID(), id, o.ID, clean(in.Note, 1000), amount, c.shipping, in.Restock,
		actorName(ctx), key); err != nil {
		return err
	}

	// Items: unshipped units come off the fulfillment orders first, then
	// shipped ones count as returned.
	var cancelled, returned []inventory.Line
	var units int64
	for _, cl := range c.lines {
		l := cl.line
		units += cl.qty
		left := cl.qty
		rows, err := tx.Query(ctx, `SELECT fl.fulfillment_order_id, f.location_id, fl.remaining FROM fulfillment_order_lines fl
			JOIN fulfillment_orders f ON f.store_id = fl.store_id AND f.id = fl.fulfillment_order_id
			WHERE fl.order_line_id = $1 AND fl.remaining > 0 ORDER BY f.created_at FOR UPDATE OF fl`, l.ID)
		if err != nil {
			return err
		}
		type rem struct {
			fo  uuid.UUID
			loc *uuid.UUID
			n   int64
		}
		var rems []rem
		for rows.Next() {
			var r rem
			if err := rows.Scan(&r.fo, &r.loc, &r.n); err != nil {
				rows.Close()
				return err
			}
			rems = append(rems, r)
		}
		rows.Close()
		var cancelQty int64
		for _, r := range rems {
			if left == 0 {
				break
			}
			q := min(left, r.n)
			if _, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines SET remaining = remaining - $3 WHERE fulfillment_order_id = $1 AND order_line_id = $2`,
				r.fo, l.ID, q); err != nil {
				return err
			}
			if l.InventoryItemID != nil && r.loc != nil {
				cancelled = append(cancelled, inventory.Line{ItemID: *l.InventoryItemID, LocationID: *r.loc, Qty: int(q)})
			}
			left -= q
			cancelQty += q
		}
		restockType := "no_restock"
		var loc *uuid.UUID
		if in.Restock {
			restockType = "cancel"
			if left > 0 {
				restockType = "return"
				loc = in.LocationID
				if loc == nil {
					loc = l.LocationID
				}
				if l.InventoryItemID != nil && loc != nil {
					returned = append(returned, inventory.Line{ItemID: *l.InventoryItemID, LocationID: *loc, Qty: int(left)})
				}
			} else {
				loc = l.LocationID
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO refund_lines (store_id, refund_id, order_line_id, quantity, restock_type, location_id, subtotal, tax)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, tx.StoreID(), id, l.ID, cl.qty, restockType, loc, cl.subtotal, cl.tax); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET refunded_quantity = refunded_quantity + $2 WHERE id = $1`, l.ID, cl.qty); err != nil {
			return err
		}
	}
	// Unshipped units always leave "committed"; restock decides whether they
	// become available again.
	if err := s.releaseStock(ctx, tx, o.ID, cancelled, in.Restock); err != nil {
		return err
	}
	if returned, err = liveItems(ctx, tx, returned); err != nil {
		return err
	}
	if len(returned) > 0 {
		if err := s.inventory.Restock(ctx, tx, "refund", id.String(), returned); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders f SET status = 'closed' WHERE f.order_id = $1 AND f.status IN ('open', 'in_progress', 'on_hold')
		AND (SELECT coalesce(sum(remaining), 0) FROM fulfillment_order_lines fl WHERE fl.store_id = f.store_id AND fl.fulfillment_order_id = f.id) = 0`,
		o.ID); err != nil {
		return err
	}

	// Money: gift cards that paid get theirs back first (as Sooquna), the
	// rest goes to the original payment or, if asked, a new gift card.
	var toCards int64
	var refundCard string
	if amount > 0 {
		rest := amount
		if s.giftCards != nil {
			if toCards, err = s.giftCards.RefundToCards(ctx, tx, o.ID, amount, o.Currency, actorName(ctx)); err != nil {
				return err
			}
			rest -= toCards
			if rest > 0 && in.ToGiftCard {
				if refundCard, err = s.giftCards.IssueRefundCard(ctx, tx, o.ID, rest, o.Currency, actorName(ctx)); err != nil {
					return err
				}
				toCards += rest
				rest = 0
			}
		} else if in.ToGiftCard {
			return fieldErr("to_gift_card", "unavailable", "Gift cards aren't available in this store.")
		}
		method := o.PaymentMethod
		if method == "" || method == "gift_card" {
			method = "manual"
		}
		if rest > 0 {
			txnID := ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, kind, status, provider, method, amount, currency,
				actor, idempotency_key, test) VALUES ($1, $2, $3, 'refund', 'success', $9, $4, $5, $6, $7, $8, $10)`,
				tx.StoreID(), txnID, o.ID, method, rest, o.Currency, actorName(ctx), "refund:"+id.String(), manualProvider(o.Summary), o.Sample); err != nil {
				return err
			}
			if err := s.emitData(ctx, tx, "order_transaction.created", o.ID, map[string]any{"transaction_id": txnID}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET total_refunded = total_refunded + $2 WHERE id = $1`, o.ID, amount); err != nil {
			return err
		}
		if o.customerID != nil {
			if err := s.customers.AdjustSpent(ctx, tx, *o.customerID, -amount); err != nil {
				return err
			}
		}
	}
	if err := refreshStatuses(ctx, tx, o.ID); err != nil {
		return err
	}
	if err := s.emitData(ctx, tx, "refund.created", o.ID, map[string]any{"refund_id": id}); err != nil {
		return err
	}
	var msg string
	switch {
	case amount > 0:
		msg = display(amount, o.Currency) + " was refunded"
		if toCards > 0 {
			msg += " (" + display(toCards, o.Currency) + " to gift cards"
			if refundCard != "" {
				msg += ", including a new gift card ending " + refundCard
			}
			msg += ")"
		}
		if amount > toCards && gatewayPaid(o.PaymentMethod) {
			msg += " (return " + display(amount-toCards, o.Currency) + " to the buyer in " + providerName(o.PaymentMethod) + ")"
		}
		msg += "."
	default:
		msg = "Items were removed from the order without a refund."
	}
	if units > 0 && in.Restock {
		msg += fmt.Sprintf(" %d item(s) were restocked.", units)
	}
	if err := event(ctx, tx, o.ID, "refund", msg, map[string]any{"refund_id": id, "amount": decimal(amount, o.Currency)}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "order.refunded", ResourceType: "order", ResourceID: o.ID.String(),
		Metadata: map[string]any{"refund_id": id, "amount": decimal(amount, o.Currency), "units": units, "restock": in.Restock}}); err != nil {
		return err
	}
	if in.NotifyCustomer && amount > 0 {
		sum := &notify.Summary{}
		for _, cl := range c.lines {
			sum.Lines = append(sum.Lines, notify.SummaryLine{Title: cl.line.Title, Detail: cl.line.VariantTitle, Quantity: int(cl.qty),
				Amount: display(cl.subtotal, o.Currency), Image: cl.line.Image})
		}
		sum.Totals = append(sum.Totals, notify.SummaryTotal{Label: "Refund", Amount: display(amount, o.Currency), Strong: true})
		if err := s.notify.Send(ctx, tx, notify.Email{Type: "refund_notification", To: o.Email, Phone: buyerPhone(o), ButtonPath: "orders/" + o.Token, Name: buyerName(o), Locale: o.Locale,
			EventID: "refund_notification:" + id.String(), RelatedType: "order", RelatedID: o.ID.String(), Link: o.StatusURL, Summary: sum,
			Vars: map[string]string{"order": o.Name, "amount": display(amount, o.Currency)}}); err != nil {
			return err
		}
	}
	return nil
}
