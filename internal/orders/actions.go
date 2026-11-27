package orders

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

var (
	ErrCancelled      = errs.Conflict("order_cancelled", "This order is cancelled.")
	ErrNothingOwed    = errs.Conflict("nothing_outstanding", "This order has no outstanding balance.")
	ErrHasFulfillment = errs.Conflict("order_has_fulfillments", "Cancel the order's fulfillments before cancelling it.")
)

// mutate runs an action on a locked order and returns the fresh order. A
// non-nil version must match (optimistic concurrency for edits).
func (s *Service) mutate(ctx context.Context, perm authz.Permission, id uuid.UUID, version *int,
	fn func(tx db.TenantTx, o *Order) error) (Order, error) {
	if err := authz.Require(ctx, perm); err != nil {
		return Order{}, err
	}
	var out Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.load(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if version != nil && *version != o.Version {
			return ErrVersionConflict
		}
		if err := fn(tx, &o); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, id, false)
		return err
	})
	return out, err
}

func actorName(ctx context.Context) string {
	a := audit.ActorFrom(ctx)
	if a.Name != "" {
		return a.Name
	}
	return a.ID
}

// ---------- payment ----------

// MarkAsPaid records the outstanding balance as received: cash on delivery
// collected, bank transfer arrived (Sooquna "Mark as paid").
func (s *Service) MarkAsPaid(ctx context.Context, id uuid.UUID) (Order, error) {
	return s.mutate(ctx, authz.OrdersEdit, id, nil, func(tx db.TenantTx, o *Order) error {
		due := outstanding(o.total, o.received, o.State)
		if o.State != "cancelled" && due <= 0 {
			return ErrNothingOwed
		}
		return s.receive(ctx, tx, o, due, "", "", "mark_paid:"+id.String()+":"+itoa(o.received))
	})
}

// TransactionInput records money received for an order outside a payment
// provider: a deposit, cash collected on delivery, a bank transfer.
type TransactionInput struct {
	Kind    string `json:"kind"`    // sale (the only kind recorded by hand; refunds go through refunds)
	Amount  string `json:"amount"`  // up to what's still owed; default all of it
	Gateway string `json:"gateway"` // how it was paid: manual (default), cash, bank_transfer, cod, card_terminal
	Note    string `json:"note"`
}

var gateways = []string{"manual", "cash", "bank_transfer", "cod", "card_terminal"}

// RecordTransaction records a payment received for the order.
func (s *Service) RecordTransaction(ctx context.Context, id uuid.UUID, in TransactionInput, idemKey string) (Order, error) {
	if in.Kind != "" && in.Kind != "sale" {
		return Order{}, fieldErr("kind", "invalid", "Record payments (sale); refunds go through /orders/{id}/refunds.")
	}
	gateway := cmp.Or(in.Gateway, "manual")
	if !slices.Contains(gateways, gateway) {
		return Order{}, fieldErr("gateway", "invalid", "Use manual, cash, bank_transfer, cod or card_terminal.")
	}
	return s.mutate(ctx, authz.OrdersEdit, id, nil, func(tx db.TenantTx, o *Order) error {
		due := outstanding(o.total, o.received, o.State)
		amount := due
		if in.Amount != "" {
			var err error
			if amount, err = parseAmount("amount", in.Amount, o.Currency); err != nil {
				return err
			}
		}
		if amount <= 0 || amount > due {
			if due <= 0 {
				return ErrNothingOwed
			}
			return fieldErr("amount", "invalid", "Enter an amount up to the "+display(due, o.Currency)+" still owed.")
		}
		key := idemKey
		if key == "" {
			key = "txn:" + ids.New().String()
		}
		return s.receive(ctx, tx, o, amount, gateway, clean(in.Note, 500), key)
	})
}

// receive records amount as received (a successful sale in the ledger) and
// refreshes the order's payment status.
func (s *Service) receive(ctx context.Context, tx db.TenantTx, o *Order, amount int64, method, note, idemKey string) error {
	if o.State == "cancelled" {
		return ErrCancelled
	}
	id := o.ID
	if method == "" {
		method = cmp.Or(o.PaymentMethod, "manual")
	}
	// The pending sale (cash on delivery) is settled by a new row: the
	// ledger is append-only.
	var parent *uuid.UUID
	_ = tx.QueryRow(ctx, `SELECT id FROM payment_transactions WHERE order_id = $1 AND kind = 'sale' AND status = 'pending'
		ORDER BY created_at DESC LIMIT 1`, id).Scan(&parent)
	txnID := ids.New()
	if _, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, parent_id, kind, status, provider, method, amount,
		currency, actor, idempotency_key, test) VALUES ($1, $2, $3, $4, 'sale', 'success', $10, $5, $6, $7, $8, $9, $11)`,
		tx.StoreID(), txnID, id, parent, method, amount, o.Currency, actorName(ctx), idemKey, manualProvider(o.Summary), o.Sample); err != nil {
		return err
	}
	if err := s.emitData(ctx, tx, "order_transaction.created", id, map[string]any{"transaction_id": txnID}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET total_received = total_received + $2 WHERE id = $1`, id, amount); err != nil {
		return err
	}
	paidInFull := o.received+amount >= o.total
	if paidInFull {
		if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET status = 'captured' WHERE order_id = $1 AND status = 'pending'`, id); err != nil {
			return err
		}
	}
	if err := refreshStatuses(ctx, tx, id); err != nil {
		return err
	}
	msg := "A " + display(amount, o.Currency) + " payment was manually marked as paid."
	switch {
	case method == "cod":
		msg = "Cash on delivery payment of " + display(amount, o.Currency) + " was collected."
	case !paidInFull:
		msg = "A " + display(amount, o.Currency) + " payment was recorded; " + display(o.total-o.received-amount, o.Currency) + " is still owed."
	}
	if note != "" {
		msg += " " + note
	}
	if err := event(ctx, tx, id, "paid", msg, map[string]any{"amount": decimal(amount, o.Currency), "gateway": method}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "order.mark_paid", ResourceType: "order", ResourceID: id.String(),
		Metadata: map[string]any{"amount": decimal(amount, o.Currency), "gateway": method}}); err != nil {
		return err
	}
	if paidInFull {
		return s.emit(ctx, tx, "order.paid", id)
	}
	return nil
}

// ---------- cancel ----------

type CancelInput struct {
	Reason         string `json:"reason"` // customer | inventory | fraud | declined | staff | other
	Refund         bool   `json:"refund"`
	Restock        bool   `json:"restock"`
	NotifyCustomer bool   `json:"notify_customer"`
	StaffNote      string `json:"staff_note"`
	// ToGiftCard refunds as store credit (a gift card) instead of the
	// original payment.
	ToGiftCard bool `json:"to_gift_card"`

	// byCustomer: the buyer cancelled from the order page (specs-v2/60);
	// customerReason is what they picked, for the timeline.
	byCustomer     bool
	customerReason string
}

var cancelReasons = []string{"customer", "inventory", "fraud", "declined", "staff", "other"}

// Cancel cancels an unfulfilled order: unshipped stock goes back (or is
// written off), the money received can be refunded, the buyer is told.
func (s *Service) Cancel(ctx context.Context, id uuid.UUID, in CancelInput) (Order, error) {
	if !oneOf(cancelReasons, in.Reason) {
		return Order{}, fieldErr("reason", "invalid", "Choose a reason.")
	}
	return s.mutate(ctx, authz.OrdersCancel, id, nil, func(tx db.TenantTx, o *Order) error {
		if in.Refund && o.received > o.refunded {
			if err := authz.Require(ctx, authz.OrdersRefund); err != nil {
				return err
			}
		}
		return s.cancelOrder(ctx, tx, o, in)
	})
}

// cancelOrder cancels a locked order: staff (Cancel) or the buyer
// (CustomerCancel, which checks its own rules first).
func (s *Service) cancelOrder(ctx context.Context, tx db.TenantTx, o *Order, in CancelInput) error {
	id := o.ID
	{
		if o.State == "cancelled" {
			return ErrCancelled
		}
		for _, f := range o.Fulfillments {
			if f.Status == "success" {
				return ErrHasFulfillment
			}
		}
		// Refund what's left, with every remaining unit, before closing.
		if in.Refund && o.received > o.refunded {
			ri := RefundInput{Amount: decimal(o.received-o.refunded, o.Currency), Shipping: decimal(o.shippingAmt-refundedShipping(o), o.Currency),
				Restock: in.Restock, Note: "Order cancelled", NotifyCustomer: false, IdempotencyKey: "cancel:" + id.String(), ToGiftCard: in.ToGiftCard}
			for _, l := range o.Lines {
				if q := l.Quantity - l.RefundedQuantity; q > 0 {
					ri.Lines = append(ri.Lines, RefundLineInput{LineID: l.ID, Quantity: q})
				}
			}
			if err := s.refund(ctx, tx, o, ri); err != nil {
				return err
			}
		} else if err := s.releaseUnfulfilled(ctx, tx, o, in.Restock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'cancelled' WHERE order_id = $1 AND status <> 'closed'`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET state = 'cancelled', cancelled_at = now(), cancel_reason = $2, closed_at = coalesce(closed_at, now())
			WHERE id = $1`, id, in.Reason); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE payment_attempts SET status = 'cancelled' WHERE order_id = $1 AND status = 'pending'`, id); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, id); err != nil {
			return err
		}
		if s.shipping != nil && strings.Contains(string(o.ShippingLine), `"slot"`) {
			if err := s.shipping.ReleaseSlot(ctx, tx, o.Token); err != nil {
				return err
			}
		}
		msg := "Order was cancelled (" + in.Reason + ")."
		if in.byCustomer {
			msg = "The customer cancelled the order"
			if in.customerReason != "" {
				msg += " (" + in.customerReason + ")"
			}
			msg += "."
		}
		if strings.TrimSpace(in.StaffNote) != "" {
			msg += " " + clean(in.StaffNote, 500)
		}
		if err := event(ctx, tx, id, "cancelled", msg, map[string]any{"reason": in.Reason, "restock": in.Restock}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.cancelled", ResourceType: "order", ResourceID: id.String(),
			Metadata: map[string]any{"reason": in.Reason, "refund": in.Refund, "restock": in.Restock, "by_customer": in.byCustomer, "customer_reason": in.customerReason}}); err != nil {
			return err
		}
		if in.NotifyCustomer {
			if err := s.notify.Send(ctx, tx, notify.Email{Type: "order_cancelled", To: o.Email, Phone: buyerPhone(o), Name: buyerName(o), Locale: o.Locale,
				EventID: "order_cancelled:" + id.String(), RelatedType: "order", RelatedID: id.String(), Link: o.StatusURL, ButtonPath: "orders/" + o.Token,
				Vars: map[string]string{"order": o.Name}}); err != nil {
				return err
			}
		}
		return s.emitData(ctx, tx, "order.cancelled", id, map[string]any{"by_customer": in.byCustomer})
	}
}

// releaseUnfulfilled frees the stock of every unit still waiting to ship:
// back to available (restock) or written off.
func (s *Service) releaseUnfulfilled(ctx context.Context, tx db.TenantTx, o *Order, restock bool) error {
	byLine := map[uuid.UUID]Line{}
	for _, l := range o.Lines {
		byLine[l.ID] = l
	}
	var lines []inventory.Line
	for _, f := range o.FulfillmentOrders {
		if f.Location == nil || f.Status == "closed" || f.Status == "cancelled" {
			continue
		}
		for _, fl := range f.Lines {
			l := byLine[fl.LineID]
			if fl.Remaining > 0 && l.InventoryItemID != nil {
				lines = append(lines, inventory.Line{ItemID: *l.InventoryItemID, LocationID: f.Location.ID, Qty: int(fl.Remaining)})
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines fl SET remaining = 0 FROM fulfillment_orders f
		WHERE f.store_id = fl.store_id AND f.id = fl.fulfillment_order_id AND f.order_id = $1`, o.ID); err != nil {
		return err
	}
	return s.releaseStock(ctx, tx, o.ID, lines, restock)
}

// releaseStock moves committed units back to available, or writes them off.
func (s *Service) releaseStock(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, lines []inventory.Line, restock bool) error {
	lines, err := liveItems(ctx, tx, lines)
	if err != nil || len(lines) == 0 {
		return err
	}
	if restock {
		return s.inventory.CancelCommitted(ctx, tx, orderID, lines)
	}
	changes := make([]inventory.Change, 0, len(lines))
	for _, l := range lines {
		changes = append(changes, inventory.Change{ItemID: l.ItemID, LocationID: l.LocationID, State: inventory.Committed, Delta: -l.Qty,
			Reason: "other", RefType: "order", RefID: orderID.String(), Note: "Not restocked"})
	}
	_, err = s.inventory.Apply(ctx, tx, changes)
	return err
}

// liveItems drops lines whose inventory item no longer exists (the variant
// was deleted after the sale) or isn't tracked.
func liveItems(ctx context.Context, tx db.TenantTx, lines []inventory.Line) ([]inventory.Line, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	items := make([]uuid.UUID, 0, len(lines))
	for _, l := range lines {
		items = append(items, l.ItemID)
	}
	rows, err := tx.Query(ctx, `SELECT id FROM inventory_items WHERE id = ANY($1) AND tracked`, items)
	if err != nil {
		return nil, err
	}
	live := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		live[id] = true
	}
	rows.Close()
	out := lines[:0:0]
	for _, l := range lines {
		if live[l.ItemID] && l.Qty > 0 {
			out = append(out, l)
		}
	}
	return out, rows.Err()
}

// buyerPhone is where WhatsApp updates go: the order's phone, else the
// shipping or billing phone.
func buyerPhone(o *Order) string {
	if o.Phone != "" {
		return o.Phone
	}
	for _, raw := range []json.RawMessage{o.ShippingAddress, o.BillingAddress} {
		var a address.Address
		if len(raw) > 0 && json.Unmarshal(raw, &a) == nil && a.Phone != "" {
			return a.Phone
		}
	}
	return ""
}

func buyerName(o *Order) string {
	for _, raw := range []json.RawMessage{o.BillingAddress, o.ShippingAddress} {
		var a address.Address
		if len(raw) > 0 && json.Unmarshal(raw, &a) == nil && a.FirstName != "" {
			return a.FirstName
		}
	}
	if o.Customer != nil && o.Customer.Name != "" {
		return strings.Fields(o.Customer.Name)[0]
	}
	return ""
}

// ---------- archive ----------

// Archive closes an order (Sooquna "Archive"); Unarchive reopens it.
func (s *Service) Archive(ctx context.Context, id uuid.UUID, archived bool) (Order, error) {
	return s.mutate(ctx, authz.OrdersEdit, id, nil, func(tx db.TenantTx, o *Order) error {
		if o.State == "cancelled" {
			return ErrCancelled
		}
		state, kind, msg := "open", "unarchived", "Order was unarchived."
		if archived {
			state, kind, msg = "archived", "archived", "Order was archived."
		}
		if o.State == state {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET state = $2::order_state, closed_at = CASE WHEN $2::text = 'archived' THEN now() END, version = version + 1
			WHERE id = $1`, id, state); err != nil {
			return err
		}
		if err := event(ctx, tx, id, kind, msg, nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order." + kind, ResourceType: "order", ResourceID: id.String()}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", id)
	})
}

// ---------- edit details ----------

type UpdateInput struct {
	Version         int                `json:"version"`
	Note            *string            `json:"note"`
	Tags            *[]string          `json:"tags"`
	Email           *string            `json:"email"`
	Phone           *string            `json:"phone"`
	ShippingAddress *address.Address   `json:"shipping_address"`
	BillingAddress  *address.Address   `json:"billing_address"`
	Attributes      *map[string]string `json:"attributes"`
}

// Update edits what Sooquna lets staff change on a placed order: notes,
// tags, contact, and addresses (shipping only before anything shipped).
func (s *Service) Update(ctx context.Context, id uuid.UUID, in UpdateInput) (Order, error) {
	return s.mutate(ctx, authz.OrdersEdit, id, &in.Version, func(tx db.TenantTx, o *Order) error {
		var changed []string
		set := func(col string, v any) error {
			_, err := tx.Exec(ctx, `UPDATE orders SET `+col+` = $2 WHERE id = $1`, id, v)
			return err
		}
		if in.Note != nil {
			if err := set("note", strings.TrimSpace(*in.Note)); err != nil {
				return err
			}
			changed = append(changed, "note")
		}
		if in.Tags != nil {
			if err := setTags(ctx, tx, id, *in.Tags); err != nil {
				return err
			}
			changed = append(changed, "tags")
		}
		if in.Email != nil {
			e := strings.ToLower(strings.TrimSpace(*in.Email))
			if e != "" && (!strings.Contains(e, "@") || len(e) > 254) {
				return fieldErr("email", "invalid", "Enter a valid email address.")
			}
			if err := set("email", nullIfEmpty(e)); err != nil {
				return err
			}
			changed = append(changed, "email")
		}
		if in.Phone != nil {
			if err := set("phone", nullIfEmpty(clean(*in.Phone, 32))); err != nil {
				return err
			}
			changed = append(changed, "phone")
		}
		if in.ShippingAddress != nil {
			if o.DeliveryMethod != "shipping" && o.DeliveryMethod != "local_delivery" {
				return fieldErr("shipping_address", "not_shipped", "This order isn't delivered, so it has no shipping address.")
			}
			for _, f := range o.Fulfillments {
				if f.Status == "success" {
					return fieldErr("shipping_address", "fulfilled", "The shipping address can't change after items were fulfilled.")
				}
			}
			if err := validAddress("shipping_address", in.ShippingAddress); err != nil {
				return err
			}
			raw, _ := json.Marshal(in.ShippingAddress)
			if err := set("shipping_address", raw); err != nil {
				return err
			}
			changed = append(changed, "shipping address")
		}
		if in.BillingAddress != nil {
			if err := validAddress("billing_address", in.BillingAddress); err != nil {
				return err
			}
			raw, _ := json.Marshal(in.BillingAddress)
			if err := set("billing_address", raw); err != nil {
				return err
			}
			changed = append(changed, "billing address")
		}
		if in.Attributes != nil {
			raw, _ := json.Marshal(*in.Attributes)
			if *in.Attributes == nil {
				raw = []byte("{}")
			}
			if err := set("attributes", raw); err != nil {
				return err
			}
			changed = append(changed, "attributes")
		}
		if len(changed) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		for _, c := range changed {
			if c == "shipping address" || c == "email" || c == "phone" {
				if err := event(ctx, tx, id, "updated", "Changed the "+c+".", nil); err != nil {
					return err
				}
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.updated", ResourceType: "order", ResourceID: id.String(),
			Metadata: map[string]any{"fields": changed}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", id)
	})
}

func validAddress(field string, a *address.Address) error {
	if strings.TrimSpace(a.Address1) == "" && len(a.Extra) == 0 {
		return fieldErr(field+".address1", "required", "Enter an address.")
	}
	if len(a.CountryCode) != 2 {
		return fieldErr(field+".country_code", "required", "Choose a country.")
	}
	a.CountryCode = strings.ToUpper(a.CountryCode)
	return nil
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ---------- comments ----------

// Comment adds a staff comment to the timeline.
func (s *Service) Comment(ctx context.Context, id uuid.UUID, message string) (Event, error) {
	message = strings.TrimSpace(message)
	if message == "" || len([]rune(message)) > 5000 {
		return Event{}, fieldErr("message", "invalid", "Write a comment (up to 5,000 characters).")
	}
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return Event{}, err
	}
	var e Event
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.load(ctx, tx, id, false); err != nil {
			return err
		}
		a := audit.ActorFrom(ctx)
		e = Event{ID: ids.New(), Kind: "comment", Message: message, Data: map[string]any{}, Author: Author{Type: a.Type, ID: a.ID, Name: a.Name},
			CreatedAt: now(), Editable: true}
		if _, err := tx.Exec(ctx, `INSERT INTO order_events (store_id, id, order_id, kind, message, author_type, author_id, author_name, created_at)
			VALUES ($1, $2, $3, 'comment', $4, $5, $6, $7, $8)`, tx.StoreID(), e.ID, id, message, a.Type, a.ID, a.Name, e.CreatedAt); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "order.comment_added", ResourceType: "order", ResourceID: id.String()})
	})
	return e, err
}

// DeleteComment removes the caller's own comment.
func (s *Service) DeleteComment(ctx context.Context, id, eventID uuid.UUID) error {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		a := audit.ActorFrom(ctx)
		tag, err := tx.Exec(ctx, `DELETE FROM order_events WHERE id = $1 AND order_id = $2 AND kind = 'comment' AND author_type = 'user'
			AND author_id = $3`, eventID, id, a.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("comment_not_found", "Comment not found.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "order.comment_deleted", ResourceType: "order", ResourceID: id.String()})
	})
}
