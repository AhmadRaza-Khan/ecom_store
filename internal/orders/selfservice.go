package orders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/pricing"
)

// Customer self-service order changes (specs-v2/60): the buyer cancels or
// changes their own order from the order status page or their account,
// within the store's windows. The rules are checked in the same
// transaction as the change, on the locked order, so a label bought, a
// fulfilment or a hold at the same moment always wins (the window closes).
//
// Who the buyer is (signed in, or a guest with a fresh code) is checked by
// the storefront layer (internal/orderchanges); here the order's private
// token identifies the order, and the actor in ctx is the customer.

// ---------- settings (Settings > Checkout > Order changes) ----------

type ChangeSettings struct {
	Enabled             bool     `json:"enabled"`
	CancelWindowMinutes int      `json:"cancel_window_minutes"`
	EditWindowMinutes   int      `json:"edit_window_minutes"`
	AllowedEdits        []string `json:"allowed_edits"`   // quantity | remove | variant | address | contact
	PaymentMethods      []string `json:"payment_methods"` // cod | manual | card | pay_later | free
	ExcludeTags         []string `json:"exclude_tags"`
	RequireReason       bool     `json:"require_reason"`
	NotifyStaff         bool     `json:"notify_staff"`
	AllowStoreCredit    bool     `json:"allow_store_credit"`
	Version             int      `json:"version"`
}

var (
	ChangeEdits   = []string{"quantity", "remove", "variant", "address", "contact"}
	ChangeMethods = []string{"cod", "manual", "card", "pay_later", "free"}
	// CustomerCancelReasons the buyer picks from (the account page shows them).
	CustomerCancelReasons = []string{"changed_mind", "ordered_by_mistake", "found_cheaper", "delivery_too_slow", "wrong_items", "payment_issue", "other"}
)

func defaultChangeSettings() ChangeSettings {
	return ChangeSettings{CancelWindowMinutes: 60, EditWindowMinutes: 60, AllowedEdits: slices.Clone(ChangeEdits),
		PaymentMethods: []string{"cod", "manual", "free"}, ExcludeTags: []string{}, RequireReason: true, NotifyStaff: true}
}

func loadChangeSettings(ctx context.Context, tx db.TenantTx) (ChangeSettings, error) {
	st := defaultChangeSettings()
	err := tx.QueryRow(ctx, `SELECT enabled, cancel_window_minutes, edit_window_minutes, allowed_edits, payment_methods, exclude_tags,
		require_reason, notify_staff, allow_store_credit, version FROM order_change_settings WHERE store_id = $1`, tx.StoreID()).
		Scan(&st.Enabled, &st.CancelWindowMinutes, &st.EditWindowMinutes, &st.AllowedEdits, &st.PaymentMethods, &st.ExcludeTags,
			&st.RequireReason, &st.NotifyStaff, &st.AllowStoreCredit, &st.Version)
	if noRows(err) {
		st.Version = 0
		return st, nil
	}
	return st, err
}

// GetChangeSettings is the admin's settings card.
func (s *Service) GetChangeSettings(ctx context.Context) (ChangeSettings, error) {
	if err := authz.Require(ctx, authz.SettingsCheckout); err != nil {
		return ChangeSettings{}, err
	}
	var out ChangeSettings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = loadChangeSettings(ctx, tx)
		return err
	})
	return out, err
}

// UpdateChangeSettings saves the settings (version: the one read).
func (s *Service) UpdateChangeSettings(ctx context.Context, in ChangeSettings) (ChangeSettings, error) {
	if err := authz.Require(ctx, authz.SettingsCheckout); err != nil {
		return ChangeSettings{}, err
	}
	if in.CancelWindowMinutes < 0 || in.CancelWindowMinutes > 43200 {
		return ChangeSettings{}, fieldErr("cancel_window_minutes", "invalid", "Choose a window between 0 minutes and 30 days.")
	}
	if in.EditWindowMinutes < 0 || in.EditWindowMinutes > 43200 {
		return ChangeSettings{}, fieldErr("edit_window_minutes", "invalid", "Choose a window between 0 minutes and 30 days.")
	}
	for _, e := range in.AllowedEdits {
		if !slices.Contains(ChangeEdits, e) {
			return ChangeSettings{}, fieldErr("allowed_edits", "invalid", "Unknown change: "+e+".")
		}
	}
	for _, m := range in.PaymentMethods {
		if !slices.Contains(ChangeMethods, m) {
			return ChangeSettings{}, fieldErr("payment_methods", "invalid", "Unknown payment method: "+m+".")
		}
	}
	tags := []string{}
	for _, t := range in.ExcludeTags {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(tags, t) && len(tags) < 50 {
			tags = append(tags, clean(t, 100))
		}
	}
	edits, methods := uniq(in.AllowedEdits), uniq(in.PaymentMethods)
	var out ChangeSettings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := loadChangeSettings(ctx, tx)
		if err != nil {
			return err
		}
		if in.Version != cur.Version {
			return ErrVersionConflict
		}
		if _, err := tx.Exec(ctx, `INSERT INTO order_change_settings (store_id, enabled, cancel_window_minutes, edit_window_minutes, allowed_edits,
			payment_methods, exclude_tags, require_reason, notify_staff, allow_store_credit)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (store_id) DO UPDATE SET enabled = $2, cancel_window_minutes = $3, edit_window_minutes = $4, allowed_edits = $5,
				payment_methods = $6, exclude_tags = $7, require_reason = $8, notify_staff = $9, allow_store_credit = $10,
				version = order_change_settings.version + 1, updated_at = now()`,
			tx.StoreID(), in.Enabled, in.CancelWindowMinutes, in.EditWindowMinutes, edits, methods, tags, in.RequireReason, in.NotifyStaff,
			in.AllowStoreCredit); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order_change_settings.updated", ResourceType: "order_change_settings",
			Metadata: map[string]any{"enabled": in.Enabled, "cancel_window_minutes": in.CancelWindowMinutes, "edit_window_minutes": in.EditWindowMinutes,
				"allowed_edits": edits, "payment_methods": methods}}); err != nil {
			return err
		}
		out, err = loadChangeSettings(ctx, tx)
		return err
	})
	return out, err
}

func uniq(xs []string) []string {
	out := []string{}
	for _, x := range xs {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// ---------- what the buyer may do now ----------

// CustomerChanges is what the buyer may do with an order right now.
type CustomerChanges struct {
	CanCancel   bool       `json:"can_cancel"`
	CancelUntil *time.Time `json:"cancel_until,omitempty"`
	CanEdit     bool       `json:"can_edit"`
	EditUntil   *time.Time `json:"edit_until,omitempty"`
	// Edits allowed now (within the edit window): quantity, remove,
	// variant, address, contact.
	Edits         []string `json:"edits"`
	RequireReason bool     `json:"require_reason"`
	StoreCredit   bool     `json:"store_credit"` // a paid order may be refunded as store credit
	// Closed says why nothing is possible ("" while something is).
	Closed string `json:"closed,omitempty"`
}

// paymentKind groups an order's payment method for the settings.
func paymentKind(o *Order) string {
	switch {
	case o.total == 0:
		return "free"
	case o.PaymentMethod == "cod":
		return "cod"
	case o.PaymentMethod == "tabby" || o.PaymentMethod == "tamara" || o.PaymentMethod == "paylater":
		return "pay_later"
	case gatewayPaid(o.PaymentMethod):
		return "card"
	}
	return "manual"
}

// customerChanges applies the store's rules to a (locked) order.
func (s *Service) customerChanges(ctx context.Context, tx db.TenantTx, o *Order, st ChangeSettings, now time.Time) (CustomerChanges, error) {
	c := CustomerChanges{RequireReason: st.RequireReason, Edits: []string{}}
	var closedAt *time.Time
	var invoiced bool
	if err := tx.QueryRow(ctx, `SELECT o.customer_changes_closed_at,
		EXISTS (SELECT 1 FROM invoices i WHERE i.store_id = o.store_id AND i.order_id = o.id AND i.kind = 'invoice')
		FROM orders o WHERE o.id = $1`, o.ID).Scan(&closedAt, &invoiced); err != nil {
		return c, err
	}
	closed := func(why string) (CustomerChanges, error) { c.Closed = why; return c, nil }
	switch {
	case !st.Enabled:
		return closed("off")
	case o.State == "cancelled" || o.CancelledAt != nil:
		return closed("cancelled")
	case o.Sample:
		return closed("sample")
	case closedAt != nil:
		return closed("preparing")
	}
	for _, f := range o.Fulfillments {
		if f.Status == "success" {
			return closed("fulfilled")
		}
	}
	for _, fo := range o.FulfillmentOrders {
		if fo.Status == "on_hold" {
			return closed("on_hold")
		}
	}
	if o.FulfillmentStatus != "unfulfilled" {
		return closed("fulfilled")
	}
	for _, t := range o.Tags {
		if slices.ContainsFunc(st.ExcludeTags, func(x string) bool { return strings.EqualFold(x, t) }) {
			return closed("excluded")
		}
	}
	if !slices.Contains(st.PaymentMethods, paymentKind(o)) {
		return closed("payment_method")
	}
	placed := o.ProcessedAt
	if until := placed.Add(time.Duration(st.CancelWindowMinutes) * time.Minute); now.Before(until) {
		c.CanCancel, c.CancelUntil = true, &until
	}
	if until := placed.Add(time.Duration(st.EditWindowMinutes) * time.Minute); now.Before(until) {
		c.EditUntil = &until
		for _, e := range st.AllowedEdits {
			switch e {
			case "quantity", "remove", "variant":
				if invoiced { // an issued invoice never changes (V1 15 §2): cancel instead
					continue
				}
			case "address":
				if o.DeliveryMethod != "shipping" && o.DeliveryMethod != "local_delivery" {
					continue
				}
			}
			c.Edits = append(c.Edits, e)
		}
		c.CanEdit = len(c.Edits) > 0
	}
	c.StoreCredit = st.AllowStoreCredit && s.giftCards != nil && o.received > o.refunded
	if !c.CanCancel && !c.CanEdit {
		return closed("window")
	}
	return c, nil
}

// CustomerChangesFor is what the order page offers (in the page's tx).
func (s *Service) CustomerChangesFor(ctx context.Context, tx db.TenantTx, o Order) (CustomerChanges, error) {
	st, err := loadChangeSettings(ctx, tx)
	if err != nil {
		return CustomerChanges{}, err
	}
	return s.customerChanges(ctx, tx, &o, st, time.Now())
}

var (
	ErrChangesClosed    = errs.Conflict("changes_closed", "This order can't be changed any more: the store has started preparing it, or the time to change it has passed. Contact the store for help.")
	ErrChangeNotAllowed = errs.Conflict("change_not_allowed", "The store doesn't allow this change for your order.")
)

// lockByToken loads the order for a customer change, locked, with the rules.
func (s *Service) lockByToken(ctx context.Context, tx db.TenantTx, token string) (*Order, ChangeSettings, CustomerChanges, error) {
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM orders WHERE token = $1`, token).Scan(&id); err != nil {
		if noRows(err) {
			return nil, ChangeSettings{}, CustomerChanges{}, ErrNotFound
		}
		return nil, ChangeSettings{}, CustomerChanges{}, err
	}
	o, err := s.load(ctx, tx, id, true)
	if err != nil {
		return nil, ChangeSettings{}, CustomerChanges{}, err
	}
	st, err := loadChangeSettings(ctx, tx)
	if err != nil {
		return nil, st, CustomerChanges{}, err
	}
	c, err := s.customerChanges(ctx, tx, &o, st, time.Now())
	return &o, st, c, err
}

// asBuyer: the buyer's changes run without a staff member, so they see the
// whole order (no location scope). Who acted is the audit actor the caller
// set (the customer), or the payment that applied the change.
func asBuyer(ctx context.Context) context.Context {
	if _, ok := authz.FromContext(ctx); ok {
		return ctx
	}
	return authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Customer"})
}

// CloseCustomerChanges closes the buyer's window at once: staff are
// buying a label (couriers call it before the courier).
func (s *Service) CloseCustomerChanges(ctx context.Context, orderID uuid.UUID) error {
	return s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE orders SET customer_changes_closed_at = coalesce(customer_changes_closed_at, now()) WHERE id = $1`, orderID)
		return err
	})
}

// ---------- the record ----------

func (s *Service) recordRequest(ctx context.Context, tx db.TenantTx, o *Order, kind, status string, payload any, reason, note string,
	due, refund int64) (uuid.UUID, error) {
	raw, _ := json.Marshal(payload)
	id := ids.New()
	var applied *time.Time
	if status == "applied" {
		now := time.Now()
		applied = &now
	}
	_, err := tx.Exec(ctx, `INSERT INTO order_customer_requests (store_id, id, order_id, customer_id, kind, status, payload, reason, note,
		amount_due, amount_refund, currency, applied_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		tx.StoreID(), id, o.ID, o.customerID, kind, status, raw, reason, note, due, refund, o.Currency, applied)
	return id, err
}

// Staff notifications about customers' changes (titles: notify locales,
// "<type>.title", in each viewer's language).
var staffTitles = map[string]string{
	"order_cancelled_by_customer": "Order {order} was cancelled by the customer",
	"order_changed_by_customer":   "Order {order} was changed by the customer",
	"order_customer_refund":       "Order {order}: refund {amount} to the customer in {provider}",
}

// tellStaff: an in-app notification (and phone push) about a customer
// change. A refund staff must make in the provider's portal always goes
// out, whatever the settings say.
func (s *Service) tellStaff(ctx context.Context, tx db.TenantTx, st ChangeSettings, typ string, o *Order, refund int64) error {
	urgent := refund > 0 && gatewayPaid(o.PaymentMethod)
	vars := map[string]string{"order": o.Name}
	if urgent {
		typ = "order_customer_refund"
		vars["amount"], vars["provider"] = display(refund, o.Currency), providerName(o.PaymentMethod)
	} else if !st.NotifyStaff {
		return nil
	}
	title := staffTitles[typ]
	for k, v := range vars {
		title = strings.ReplaceAll(title, "{"+k+"}", v)
	}
	sev := "info"
	if urgent {
		sev = "warning"
	}
	return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: typ, Permission: authz.OrdersView, Severity: sev, Title: title,
		Link: "/orders/" + o.ID.String(), Vars: vars})
}

// ---------- cancel ----------

type CustomerCancelInput struct {
	Reason      string `json:"reason"`
	Note        string `json:"note"`
	StoreCredit bool   `json:"store_credit"`
}

// CustomerCancel cancels the order for the buyer: stock goes back, what was
// paid is refunded (to the original payment, or as store credit if the
// store allows it), both sides are told.
func (s *Service) CustomerCancel(ctx context.Context, token string, in CustomerCancelInput) (Order, error) {
	ctx = asBuyer(ctx)
	if in.Reason != "" && !slices.Contains(CustomerCancelReasons, in.Reason) {
		return Order{}, fieldErr("reason", "invalid", "Choose a reason.")
	}
	var out Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, st, c, err := s.lockByToken(ctx, tx, token)
		if err != nil {
			return err
		}
		if !c.CanCancel {
			return ErrChangesClosed
		}
		if st.RequireReason && in.Reason == "" {
			return fieldErr("reason", "required", "Choose a reason.")
		}
		paid := o.received - o.refunded
		credit := in.StoreCredit && c.StoreCredit
		ci := CancelInput{Reason: "customer", Refund: paid > 0, Restock: true, NotifyCustomer: true, ToGiftCard: credit,
			StaffNote: clean(in.Note, 500), byCustomer: true, customerReason: in.Reason}
		if err := s.cancelOrder(ctx, tx, o, ci); err != nil {
			return err
		}
		if _, err := s.recordRequest(ctx, tx, o, "cancel", "applied", map[string]any{"store_credit": credit}, in.Reason, clean(in.Note, 500), 0, paid); err != nil {
			return err
		}
		// A card or pay-later payment isn't returned automatically: staff
		// refund it in the provider's portal, so they're always told.
		owed := paid
		if credit {
			owed = 0
		}
		if err := s.tellStaff(ctx, tx, st, "order_cancelled_by_customer", o, owed); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, o.ID, false)
		return err
	})
	return out, err
}

// ---------- edit ----------

// VariantChange swaps a line for another variant of the same product
// (another size or colour).
type VariantChange struct {
	LineID    uuid.UUID `json:"line_id"`
	VariantID uuid.UUID `json:"variant_id"`
}

type CustomerEditInput struct {
	SetQuantity []EditQuantity  `json:"set_quantity"`
	Variants    []VariantChange `json:"variants"`
}

// CustomerEditResult is the order as the edit leaves it (or would, for a
// preview), and the money: what's owed before the edit applies (a paid
// order costing more), or refunded.
type CustomerEditResult struct {
	Order        Order      `json:"order"`
	Changes      []string   `json:"changes"`
	AmountDue    string     `json:"amount_due"`
	Refund       string     `json:"refund"`
	NeedsPayment bool       `json:"needs_payment"`
	RequestID    *uuid.UUID `json:"request_id,omitempty"`
	due, refund  int64
}

var errEditPreview = errors.New("orders: customer edit preview")

// CustomerEdit changes the order's items for the buyer. With preview, nothing
// is saved. A paid order that would cost more isn't changed yet: the edit
// waits for the difference to be paid (NeedsPayment, RequestID), then
// applies (PayChangeIn).
func (s *Service) CustomerEdit(ctx context.Context, token string, in CustomerEditInput, preview bool) (CustomerEditResult, error) {
	ctx = asBuyer(ctx)
	if len(in.SetQuantity) == 0 && len(in.Variants) == 0 {
		return CustomerEditResult{}, fieldErr("set_quantity", "required", "Change a quantity or an option first.")
	}
	res, err := s.customerEditTx(ctx, token, in, true)
	if err != nil || preview {
		return res, err
	}
	if res.due > 0 {
		// Paid online and costing more: record the change and collect the
		// difference first; the order stays as it is until then.
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			o, _, c, err := s.lockByToken(ctx, tx, token)
			if err != nil {
				return err
			}
			if !c.CanEdit {
				return ErrChangesClosed
			}
			id, err := s.recordRequest(ctx, tx, o, "edit", "pending_payment", in, "", "", res.due, 0)
			res.RequestID = &id
			return err
		})
		res.NeedsPayment = true
		return res, err
	}
	return s.customerEditTx(ctx, token, in, false)
}

// customerEditTx applies the edit in one transaction (rolled back for a
// preview).
func (s *Service) customerEditTx(ctx context.Context, token string, in CustomerEditInput, dry bool) (CustomerEditResult, error) {
	var res CustomerEditResult
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, st, c, err := s.lockByToken(ctx, tx, token)
		if err != nil {
			return err
		}
		if !c.CanEdit {
			return ErrChangesClosed
		}
		changes, err := s.applyCustomerEdit(ctx, tx, o, c, in)
		if err != nil {
			return err
		}
		after, err := s.load(ctx, tx, o.ID, false)
		if err != nil {
			return err
		}
		res.Order, res.Changes = after, changes
		paid := after.received - after.refunded
		online := gatewayPaid(o.PaymentMethod) && o.received > 0
		if after.total > paid && online {
			res.due = after.total - paid
		}
		if paid > after.total {
			res.refund = paid - after.total
		}
		res.AmountDue, res.Refund = decimal(res.due, o.Currency), decimal(res.refund, o.Currency)
		if dry || res.due > 0 {
			return errEditPreview
		}
		if err := s.finishCustomerEdit(ctx, tx, o, st, changes, res.refund); err != nil {
			return err
		}
		if _, err := s.recordRequest(ctx, tx, o, "edit", "applied", in, "", "", 0, res.refund); err != nil {
			return err
		}
		res.Order, err = s.load(ctx, tx, o.ID, false)
		return err
	})
	if errors.Is(err, errEditPreview) {
		return res, nil
	}
	return res, err
}

// applyCustomerEdit makes the item changes the rules allow, then re-prices.
func (s *Service) applyCustomerEdit(ctx context.Context, tx db.TenantTx, o *Order, c CustomerChanges, in CustomerEditInput) ([]string, error) {
	lineOf := func(id uuid.UUID) (Line, bool) {
		i := slices.IndexFunc(o.Lines, func(l Line) bool { return l.ID == id })
		if i < 0 {
			return Line{}, false
		}
		return o.Lines[i], true
	}
	var changes []string
	for i, q := range in.SetQuantity {
		l, ok := lineOf(q.LineID)
		if !ok || l.GiftCard || l.VariantID == nil {
			return nil, fieldErr(fmt.Sprintf("set_quantity[%d]", i), "invalid", "This item can't be changed.")
		}
		need := "quantity"
		if q.Quantity == 0 {
			need = "remove"
		}
		if !slices.Contains(c.Edits, need) {
			return nil, ErrChangeNotAllowed
		}
		if q.Quantity < 0 || q.Quantity > 999 {
			return nil, fieldErr(fmt.Sprintf("set_quantity[%d]", i), "invalid", "Choose a quantity between 0 and 999.")
		}
		if q.Quantity == l.Quantity {
			continue
		}
		ch, err := s.setLineQuantity(ctx, tx, o.ID, q, fmt.Sprintf("set_quantity[%d]", i))
		if err != nil {
			return nil, err
		}
		changes = append(changes, ch)
	}
	if len(in.Variants) > 0 && !slices.Contains(c.Edits, "variant") {
		return nil, ErrChangeNotAllowed
	}
	if len(in.Variants) > 0 {
		vids := []uuid.UUID{}
		for _, v := range in.Variants {
			vids = append(vids, v.VariantID)
		}
		variants, err := s.catalog.CartVariants(ctx, tx, vids)
		if err != nil {
			return nil, err
		}
		for i, v := range in.Variants {
			field := fmt.Sprintf("variants[%d]", i)
			l, ok := lineOf(v.LineID)
			nv, found := variants[v.VariantID]
			if !ok || l.GiftCard || l.VariantID == nil || l.ProductID == nil || !found || nv.ProductID != *l.ProductID || nv.GiftCard {
				return nil, fieldErr(field, "invalid", "Choose another option of the same product.")
			}
			if *l.VariantID == v.VariantID {
				continue
			}
			// The quantity left on the line moves to the new option.
			var qty int64
			if err := tx.QueryRow(ctx, `SELECT quantity FROM order_lines WHERE id = $1`, l.ID).Scan(&qty); err != nil {
				return nil, err
			}
			if qty <= 0 {
				continue
			}
			if _, err := s.setLineQuantity(ctx, tx, o.ID, EditQuantity{LineID: l.ID, Quantity: 0}, field); err != nil {
				return nil, err
			}
			cur, err := s.load(ctx, tx, o.ID, false)
			if err != nil {
				return nil, err
			}
			if _, err := s.addLines(ctx, tx, o.ID, cur, []EditAddLine{{VariantID: &v.VariantID, Quantity: qty}}); err != nil {
				return nil, err
			}
			to := nv.VariantTitle
			if to == "" {
				to = nv.ProductTitle
			}
			changes = append(changes, fmt.Sprintf("%s changed from %s to %s", l.Title, cmpStr(l.VariantTitle, l.Title), to))
		}
	}
	if len(changes) == 0 {
		return nil, fieldErr("set_quantity", "unchanged", "Nothing changed.")
	}
	// Removing everything is a cancellation, with its own window and reason.
	var left bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_lines WHERE order_id = $1 AND quantity > 0)`, o.ID).Scan(&left); err != nil {
		return nil, err
	}
	if !left {
		return nil, fieldErr("set_quantity", "empty", "To remove everything, cancel the order instead.")
	}
	dc, err := s.recheckDiscounts(ctx, tx, o.ID)
	if err != nil {
		return nil, err
	}
	changes = append(changes, dc...)
	if err := s.retax(ctx, tx, o.ID); err != nil {
		return nil, err
	}
	return changes, refreshStatuses(ctx, tx, o.ID)
}

// finishCustomerEdit: timeline, audit, events, the refund of any
// difference, and both sides told.
func (s *Service) finishCustomerEdit(ctx context.Context, tx db.TenantTx, o *Order, st ChangeSettings, changes []string, refund int64) error {
	msg := "The customer changed the order: " + joinChanges(changes) + "."
	if err := event(ctx, tx, o.ID, "edited", msg, map[string]any{"changes": changes, "by_customer": true}); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "order.edited", ResourceType: "order", ResourceID: o.ID.String(),
		Metadata: map[string]any{"changes": changes, "by_customer": true}}); err != nil {
		return err
	}
	if refund > 0 {
		cur, err := s.load(ctx, tx, o.ID, true)
		if err != nil {
			return err
		}
		if err := s.refund(ctx, tx, &cur, RefundInput{Amount: decimal(refund, o.Currency), Note: "The customer changed the order", NotifyCustomer: true,
			IdempotencyKey: "customer_edit:" + o.ID.String() + ":" + itoa(cur.total)}); err != nil {
			return err
		}
	}
	if err := s.emitData(ctx, tx, "order.edited", o.ID, map[string]any{"by_customer": true}); err != nil {
		return err
	}
	if err := s.emit(ctx, tx, "order.updated", o.ID); err != nil {
		return err
	}
	after, err := s.load(ctx, tx, o.ID, false)
	if err != nil {
		return err
	}
	if err := s.notify.Send(ctx, tx, notify.Email{Type: "order_edited", To: after.Email, Phone: buyerPhone(&after), Name: buyerName(&after),
		Locale: after.Locale, EventID: "order_edited:" + o.ID.String() + ":" + itoa(after.total) + ":" + itoa(int64(after.Version)),
		RelatedType: "order", RelatedID: o.ID.String(), Link: after.StatusURL, ButtonPath: "orders/" + after.Token,
		Vars: map[string]string{"order": after.Name, "total": display(after.total, after.Currency)}}); err != nil {
		return err
	}
	return s.tellStaff(ctx, tx, st, "order_changed_by_customer", o, refund)
}

// recheckDiscounts re-applies the order's discounts to the edited items
// (specs-v2/60 §2): an order or shipping discount whose minimum isn't met
// any more comes off, and a percentage off the whole order is worked out
// again on the new subtotal. Product discounts stay per unit.
func (s *Service) recheckDiscounts(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]string, error) {
	var raw, shipRaw []byte
	var currency string
	if err := tx.QueryRow(ctx, `SELECT discount_applications, shipping_line, currency FROM orders WHERE id = $1`, orderID).Scan(&raw, &shipRaw, &currency); err != nil {
		return nil, err
	}
	var apps []checkout.AppliedDiscount
	if err := json.Unmarshal(raw, &apps); err != nil || len(apps) == 0 {
		return nil, nil //nolint:nilerr // no discounts to look at
	}
	lines, err := loadEditLines(ctx, tx, orderID, nil)
	if err != nil {
		return nil, err
	}
	var subtotal, items int64
	for _, l := range lines {
		subtotal += l.price*l.quantity - productAllocation(l.allocations)
		items += l.quantity
	}
	var changes []string
	var kept []checkout.AppliedDiscount
	var orderDisc int64
	dropShipping := false
	for _, a := range apps {
		if a.Class != pricing.ClassOrder && a.Class != pricing.ClassShipping {
			kept = append(kept, a)
			continue
		}
		var valueType string
		var value int64
		var appliesTo, minReq []byte
		err := tx.QueryRow(ctx, `SELECT value_type, value, applies_to, min_requirement FROM discounts WHERE id = $1`, a.DiscountID).
			Scan(&valueType, &value, &appliesTo, &minReq)
		if err != nil && !noRows(err) {
			return nil, err
		}
		var req struct {
			Type     string `json:"type"`
			Amount   int64  `json:"amount"`
			Quantity int64  `json:"quantity"`
		}
		var to struct {
			All bool `json:"all"`
		}
		_ = json.Unmarshal(minReq, &req)
		_ = json.Unmarshal(appliesTo, &to)
		if (req.Type == "amount" && subtotal < req.Amount) || (req.Type == "quantity" && items < req.Quantity) {
			changes = append(changes, a.Title+" no longer applies")
			if a.Class == pricing.ClassShipping {
				dropShipping = true
			}
			continue
		}
		if a.Class == pricing.ClassOrder {
			if err == nil && valueType == "percentage" && to.All {
				a.Amount = (subtotal*value + 5000) / 10000
			}
			a.Amount = min(a.Amount, subtotal)
			orderDisc += a.Amount
		}
		kept = append(kept, a)
	}
	if kept == nil {
		kept = []checkout.AppliedDiscount{}
	}
	out, _ := json.Marshal(kept)
	if _, err := tx.Exec(ctx, `UPDATE orders SET discount_applications = $2, order_discount = $3 WHERE id = $1`, orderID, out, orderDisc); err != nil {
		return nil, err
	}
	if dropShipping && len(shipRaw) > 0 {
		var sl map[string]any
		if json.Unmarshal(shipRaw, &sl) == nil {
			price, _ := sl["price"].(float64)
			sl["discount"] = 0
			nraw, _ := json.Marshal(sl)
			if _, err := tx.Exec(ctx, `UPDATE orders SET shipping_line = $2, total_shipping = $3 WHERE id = $1`, orderID, nraw, int64(price)); err != nil {
				return nil, err
			}
		}
	}
	return changes, nil
}

// ---------- paying for an edit (payments call these) ----------

// ChangePayment is the difference an edit cost, paid at a provider.
type ChangePayment struct {
	Provider, Method, Reference string
	Amount                      int64
	AttemptID                   uuid.UUID
	Test                        bool
}

// PayChangeIn applies a paid edit, once, and records the payment on the
// order. If the order can't be changed any more (staff started preparing
// it while the buyer paid), the payment is still recorded and staff are
// told to refund it. Returns the order's id.
func (s *Service) PayChangeIn(ctx context.Context, tx db.TenantTx, requestID uuid.UUID, p ChangePayment) (uuid.UUID, error) {
	ctx = asBuyer(ctx)
	var orderID uuid.UUID
	var status string
	var payload []byte
	if err := tx.QueryRow(ctx, `SELECT order_id, status, payload FROM order_customer_requests WHERE id = $1 FOR UPDATE`, requestID).
		Scan(&orderID, &status, &payload); err != nil {
		return uuid.Nil, err
	}
	if status == "applied" || status == "rejected" {
		return orderID, nil
	}
	var token string
	if err := tx.QueryRow(ctx, `SELECT token FROM orders WHERE id = $1`, orderID).Scan(&token); err != nil {
		return uuid.Nil, err
	}
	var in CustomerEditInput
	_ = json.Unmarshal(payload, &in)
	o, st, c, err := s.lockByToken(ctx, tx, token)
	if err != nil {
		return uuid.Nil, err
	}
	var changes []string
	applied := c.CanEdit
	if applied {
		// The edit runs in a savepoint: if it can't apply now (stock ran
		// out meanwhile), the payment is still kept.
		sp, err := tx.PgxTx().Begin(ctx)
		if err != nil {
			return uuid.Nil, err
		}
		if changes, err = s.applyCustomerEdit(ctx, tx, o, c, in); err != nil {
			_ = sp.Rollback(ctx)
			applied = false
		} else if err := sp.Commit(ctx); err != nil {
			return uuid.Nil, err
		}
	}
	if err := s.receiveGateway(ctx, tx, o.ID, p); err != nil {
		return uuid.Nil, err
	}
	if !applied {
		if _, err := tx.Exec(ctx, `UPDATE order_customer_requests SET status = 'rejected' WHERE id = $1`, requestID); err != nil {
			return uuid.Nil, err
		}
		if err := event(ctx, tx, o.ID, "customer_change_failed", "The customer paid "+display(p.Amount, o.Currency)+
			" to change the order, but it couldn't be changed any more. Refund the payment.", map[string]any{"request_id": requestID}); err != nil {
			return uuid.Nil, err
		}
		return o.ID, s.tellStaff(ctx, tx, st, "order_changed_by_customer", o, p.Amount)
	}
	if err := s.finishCustomerEdit(ctx, tx, o, st, changes, 0); err != nil {
		return uuid.Nil, err
	}
	_, err = tx.Exec(ctx, `UPDATE order_customer_requests SET status = 'applied', applied_at = now() WHERE id = $1`, requestID)
	return o.ID, err
}

// ChangePaymentFailed: the buyer didn't pay; the order stays unchanged.
func (s *Service) ChangePaymentFailed(ctx context.Context, tx db.TenantTx, requestID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE order_customer_requests SET status = 'payment_failed' WHERE id = $1 AND status = 'pending_payment'`, requestID)
	return err
}

// ChangeRequestOrder is the order a change belongs to (to send the buyer back).
func (s *Service) ChangeRequestOrder(ctx context.Context, tx db.TenantTx, requestID uuid.UUID) (token string, due int64, currency string, err error) {
	err = tx.QueryRow(ctx, `SELECT o.token, r.amount_due, r.currency FROM order_customer_requests r JOIN orders o ON o.store_id = r.store_id AND o.id = r.order_id
		WHERE r.id = $1 AND r.status = 'pending_payment'`, requestID).Scan(&token, &due, &currency)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// receiveGateway records a provider payment on an order (the ledger is
// append-only) and refreshes its payment status.
func (s *Service) receiveGateway(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, p ChangePayment) error {
	txnID := ids.New()
	tag, err := tx.Exec(ctx, `INSERT INTO payment_transactions (store_id, id, order_id, attempt_id, kind, status, provider, method, amount, currency,
		gateway_ref, test, actor, idempotency_key) SELECT $1, $2, $3, $4, 'sale', 'success', $5, $6, $7, currency, nullif($8, ''), $9, 'customer', $10
		FROM orders WHERE id = $3 ON CONFLICT (store_id, idempotency_key) DO NOTHING`,
		tx.StoreID(), txnID, orderID, p.AttemptID, p.Provider, p.Method, p.Amount, p.Reference, p.Test, "sale:"+p.AttemptID.String())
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
	if err := event(ctx, tx, orderID, "paid", "The customer paid "+display(p.Amount, currency)+" for a change to the order.", map[string]any{"amount": decimal(p.Amount, currency)}); err != nil {
		return err
	}
	return s.emitData(ctx, tx, "order_transaction.created", orderID, map[string]any{"transaction_id": txnID})
}

// ---------- address and contact ----------

// CustomerAddress changes where the order goes (same country: the shipping
// rate stays right), before anything was prepared.
func (s *Service) CustomerAddress(ctx context.Context, token string, a address.Address) (Order, error) {
	ctx = asBuyer(ctx)
	var out Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, st, c, err := s.lockByToken(ctx, tx, token)
		if err != nil {
			return err
		}
		if !slices.Contains(c.Edits, "address") {
			return ErrChangesClosed
		}
		var cur address.Address
		_ = json.Unmarshal(o.ShippingAddress, &cur)
		if cur.CountryCode != "" && !strings.EqualFold(cur.CountryCode, a.CountryCode) {
			return fieldErr("shipping_address.country_code", "country", "The new address must be in the same country. Contact the store to ship elsewhere.")
		}
		if err := validAddress("shipping_address", &a); err != nil {
			return err
		}
		raw, _ := json.Marshal(a)
		if _, err := tx.Exec(ctx, `UPDATE orders SET shipping_address = $2, version = version + 1 WHERE id = $1`, o.ID, raw); err != nil {
			return err
		}
		if _, err := s.recordRequest(ctx, tx, o, "address", "applied", a, "", "", 0, 0); err != nil {
			return err
		}
		if err := event(ctx, tx, o.ID, "address_changed", "The customer changed the shipping address.", map[string]any{"by_customer": true}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.address_changed", ResourceType: "order", ResourceID: o.ID.String(),
			Metadata: map[string]any{"by_customer": true}}); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "order.updated", o.ID); err != nil {
			return err
		}
		if err := s.tellStaff(ctx, tx, st, "order_changed_by_customer", o, 0); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, o.ID, false)
		return err
	})
	return out, err
}

type CustomerContactInput struct {
	Email *string `json:"email"`
	Phone *string `json:"phone"`
}

// CustomerContact changes where order updates go.
func (s *Service) CustomerContact(ctx context.Context, token string, in CustomerContactInput) (Order, error) {
	ctx = asBuyer(ctx)
	var out Order
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, st, c, err := s.lockByToken(ctx, tx, token)
		if err != nil {
			return err
		}
		if !slices.Contains(c.Edits, "contact") {
			return ErrChangesClosed
		}
		email, phone := o.Email, o.Phone
		if in.Email != nil {
			email = strings.ToLower(strings.TrimSpace(*in.Email))
			if email != "" && (!strings.Contains(email, "@") || len(email) > 254) {
				return fieldErr("email", "invalid", "Enter a valid email address.")
			}
		}
		if in.Phone != nil {
			phone = clean(*in.Phone, 32)
			if phone != "" && strings.Trim(phone, "+0123456789 -()") != "" {
				return fieldErr("phone", "invalid", "Enter a phone number with digits only.")
			}
		}
		if email == "" && phone == "" {
			return fieldErr("email", "required", "Keep an email address or a phone number for order updates.")
		}
		if email == o.Email && phone == o.Phone {
			out = *o
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET email = $2, phone = $3, version = version + 1 WHERE id = $1`, o.ID, nullIfEmpty(email), nullIfEmpty(phone)); err != nil {
			return err
		}
		if _, err := s.recordRequest(ctx, tx, o, "contact", "applied", map[string]any{"email": email, "phone": phone}, "", "", 0, 0); err != nil {
			return err
		}
		if err := event(ctx, tx, o.ID, "contact_changed", "The customer changed the contact details for order updates.", map[string]any{"by_customer": true}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.contact_changed", ResourceType: "order", ResourceID: o.ID.String(),
			Metadata: map[string]any{"by_customer": true}}); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "order.updated", o.ID); err != nil {
			return err
		}
		if err := s.tellStaff(ctx, tx, st, "order_changed_by_customer", o, 0); err != nil {
			return err
		}
		out, err = s.load(ctx, tx, o.ID, false)
		return err
	})
	return out, err
}
