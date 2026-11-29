package orders

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Point of sale orders (specs-v2/39): sold at a till, with no checkout. The
// items the buyer takes come out of the device's location and are handed
// over at once; items to ship go through the usual fulfillment. Payment is
// one or more tenders (cash with change, a card on a terminal, a gift card),
// or none when the buyer pays later.

// Tender is one payment at the till.
type Tender struct {
	Method    string // cash | card_present | gift_card | other
	Amount    int64  // what this tender pays (cash: after change)
	Provider  string // card terminal, "gift_card"…
	Reference string // terminal approval code, gift card last 4
}

// POSLine is a variant, or a custom item; Ship sends it to the buyer
// instead of handing it over.
type POSLine struct {
	VariantID *uuid.UUID
	Custom    *CustomItem
	Quantity  int64
	UnitPrice *int64 // a price changed at the till (pos.price_override)
	Discount  *DiscountInput
	Ship      bool
}

type POSOrderInput struct {
	Lines      []POSLine
	Discount   *DiscountInput
	CustomerID *uuid.UUID
	Email      string
	Phone      string
	ShipTo     *address.Address // needed when a line ships
	Shipping   *ShippingInput
	Note       string
	Tip        int64
	Tenders    []Tender
	Unpaid     bool // pay later (B2B, accounts)
	LocationID uuid.UUID
	DeviceID   uuid.UUID
	ShiftID    *uuid.UUID
	StaffID    uuid.UUID
	StaffName  string
	Location   string // its name, for the timeline
	// Offline: a sale already made while the device was offline. Stock may
	// go below zero (the staff are told) rather than refusing it.
	Offline     bool
	ProcessedAt time.Time
}

func (in POSOrderInput) draft() DraftInput {
	d := DraftInput{CustomerID: in.CustomerID, Email: strings.TrimSpace(in.Email), Phone: strings.TrimSpace(in.Phone), Discount: in.Discount,
		Note: in.Note, Shipping: in.Shipping, Tags: []string{"pos"}}
	if in.ShipTo != nil {
		d.ShippingAddress = in.ShipTo
	}
	for _, l := range in.Lines {
		d.Lines = append(d.Lines, DraftLineInput{VariantID: l.VariantID, Custom: l.Custom, Quantity: l.Quantity, Discount: l.Discount, UnitPrice: l.UnitPrice})
	}
	return d
}

// PricePOS prices a till cart the way the order will be priced.
func (s *Service) PricePOS(ctx context.Context, tx db.TenantTx, in POSOrderInput) (DraftOrder, error) {
	d := in.draft()
	if len(d.Lines) == 0 {
		return DraftOrder{}, fieldErr("lines", "required", "Add at least one item.")
	}
	if err := s.normalizeDraft(ctx, tx, &d); err != nil {
		return DraftOrder{}, err
	}
	out, err := s.draftView(ctx, tx, draftRow{status: "open", customerID: d.CustomerID, email: d.Email, phone: d.Phone,
		currency: current(ctx).Currency, in: d, createdAt: now(), updatedAt: now()})
	if err != nil {
		return out, err
	}
	if in.Tip > 0 {
		out.Total = decimal(minor(out.Total, out.Currency)+in.Tip, out.Currency)
	}
	return out, nil
}

// POSResult is the placed sale.
type POSResult struct {
	OrderID uuid.UUID
	Name    string
	Total   int64
	Paid    int64
	// Short: items sold offline beyond the stock here (stock went negative).
	Short bool
}

// CreatePOSOrder places a till sale in tx.
func (s *Service) CreatePOSOrder(ctx context.Context, tx db.TenantTx, in POSOrderInput) (POSResult, error) {
	if in.LocationID == uuid.Nil {
		return POSResult{}, fieldErr("location_id", "required", "The device has no location.")
	}
	d := in.draft()
	if len(d.Lines) == 0 {
		return POSResult{}, fieldErr("lines", "required", "Add at least one item.")
	}
	ships := false
	for i, l := range in.Lines {
		if l.Quantity <= 0 {
			return POSResult{}, fieldErr(fmt.Sprintf("lines[%d].quantity", i), "invalid", "Enter a quantity of 1 or more.")
		}
		ships = ships || l.Ship
	}
	if ships && in.ShipTo == nil {
		return POSResult{}, fieldErr("ship_to", "required", "Enter the address to ship to.")
	}
	if err := s.normalizeDraft(ctx, tx, &d); err != nil {
		return POSResult{}, err
	}
	currency := current(ctx).Currency
	p, err := s.priceDraft(ctx, tx, currency, d)
	if err != nil {
		return POSResult{}, err
	}
	total := p.total + max(in.Tip, 0)
	method, paid, err := checkTenders(in.Tenders, total, in.Unpaid, in.Offline)
	if err != nil {
		return POSResult{}, err
	}
	ship := map[int]bool{}
	for i, l := range in.Lines {
		ship[i] = l.Ship
	}
	short := false
	paidEvent := fmt.Sprintf("Paid %s at %s.", display(paid, currency), firstNonEmpty(in.Location, "the till"))
	id, err := s.place(ctx, tx, placement{in: d, currency: currency, customerID: d.CustomerID, source: "pos", method: method, provider: "pos",
		pending: in.Unpaid, noReceipt: true, paidEvent: paidEvent, posLocation: in.LocationID, posShip: ship, oversell: in.Offline,
		shortNote: &short, tenders: in.Tenders, tip: max(in.Tip, 0), received: &paid})
	if err != nil {
		return POSResult{}, err
	}
	processed := in.ProcessedAt
	if processed.IsZero() || processed.After(now()) {
		processed = now()
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET pos_device_id = $2, pos_shift_id = $3, pos_location_id = $4, staff_member_id = $5, processed_at = $6
		WHERE id = $1`, id, in.DeviceID, in.ShiftID, in.LocationID, in.StaffID, processed); err != nil {
		return POSResult{}, err
	}
	if in.Offline && !in.Unpaid && paid != total {
		if err := event(ctx, tx, id, "note", fmt.Sprintf("Sold offline for %s; the order's total with today's prices and taxes is %s. Collect or refund the difference if needed.",
			display(paid, currency), display(total, currency)), nil); err != nil {
			return POSResult{}, err
		}
	}
	if in.Offline {
		// Sold offline beyond the stock here: the level is now below zero.
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_lines l JOIN inventory_levels lv ON lv.store_id = l.store_id
			AND lv.inventory_item_id = l.inventory_item_id AND lv.location_id = $2 WHERE l.order_id = $1 AND lv.available < 0)`, id, in.LocationID).
			Scan(&short); err != nil {
			return POSResult{}, err
		}
	}
	if err := s.handOver(ctx, tx, id, in.LocationID, ship); err != nil {
		return POSResult{}, err
	}
	msg := fmt.Sprintf("Sold at %s by %s (point of sale).", firstNonEmpty(in.Location, "the till"), firstNonEmpty(in.StaffName, "staff"))
	if in.Offline {
		msg = fmt.Sprintf("Sold offline at %s by %s (point of sale), synced when the device was back online.",
			firstNonEmpty(in.Location, "the till"), firstNonEmpty(in.StaffName, "staff"))
	}
	if err := event(ctx, tx, id, "note", msg, map[string]any{"pos_device_id": in.DeviceID, "staff_member_id": in.StaffID}); err != nil {
		return POSResult{}, err
	}
	if short {
		if err := event(ctx, tx, id, "note", "Some items were sold offline beyond the stock at this location: their stock is now below zero. Count or receive stock to correct it.", nil); err != nil {
			return POSResult{}, err
		}
	}
	if err := refreshStatuses(ctx, tx, id); err != nil {
		return POSResult{}, err
	}
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM orders WHERE id = $1`, id).Scan(&name); err != nil {
		return POSResult{}, err
	}
	return POSResult{OrderID: id, Name: name, Total: total, Paid: paid, Short: short}, nil
}

// checkTenders: the tenders pay the total exactly (cash may be more: the
// change is given back and only what pays is recorded), unless it's paid later.
//
// offline: the device priced the sale without the server (taxes, discount
// rules may round differently), so what was paid is recorded as it was and
// any difference is left on the order for staff to see.
func checkTenders(ts []Tender, total int64, unpaid, offline bool) (method string, paid int64, err error) {
	if unpaid {
		if len(ts) > 0 {
			return "", 0, fieldErr("tenders", "invalid", "A sale paid later has no payments yet.")
		}
		return "pay_later", 0, nil
	}
	methods := map[string]bool{}
	for i, t := range ts {
		switch t.Method {
		case "cash", "card_present", "gift_card", "other":
		default:
			return "", 0, fieldErr(fmt.Sprintf("tenders[%d].method", i), "invalid", "Choose cash, card, gift card or other.")
		}
		if t.Amount <= 0 {
			return "", 0, fieldErr(fmt.Sprintf("tenders[%d].amount", i), "invalid", "Enter an amount.")
		}
		methods[t.Method] = true
		paid += t.Amount
	}
	if total > 0 && len(ts) == 0 {
		return "", 0, fieldErr("tenders", "required", "Take a payment, or mark the sale as paid later.")
	}
	if paid != total && !offline {
		return "", 0, fieldErr("tenders", "mismatch", fmt.Sprintf("The payments add up to %d, the sale is %d.", paid, total))
	}
	switch {
	case len(methods) > 1:
		method = "split"
	case len(ts) == 1:
		method = ts[0].Method
	default:
		method = "free"
	}
	return method, paid, nil
}

// handOver fulfills what the buyer takes from the till: the order lines
// at the device's location that don't ship.
func (s *Service) handOver(ctx context.Context, tx db.TenantTx, orderID, locationID uuid.UUID, ship map[int]bool) error {
	rows, err := tx.Query(ctx, `SELECT id, quantity, inventory_item_id, location_id FROM order_lines WHERE order_id = $1 ORDER BY position`, orderID)
	if err != nil {
		return err
	}
	type line struct {
		id   uuid.UUID
		qty  int64
		item *uuid.UUID
		loc  *uuid.UUID
	}
	var lines []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.qty, &l.item, &l.loc); err != nil {
			rows.Close()
			return err
		}
		lines = append(lines, l)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var stock []inventory.Line
	var taken []line
	for i, l := range lines {
		if ship[i] {
			continue
		}
		taken = append(taken, l)
		if l.item != nil && l.loc != nil {
			stock = append(stock, inventory.Line{ItemID: *l.item, LocationID: *l.loc, Qty: int(l.qty)})
		}
	}
	if len(taken) == 0 {
		return nil
	}
	if len(stock) > 0 {
		if err := s.inventory.Fulfil(ctx, tx, orderID, stock); err != nil {
			return err
		}
	}
	fid := ids.New()
	var name string
	if err := tx.QueryRow(ctx, `SELECT name FROM orders WHERE id = $1`, orderID).Scan(&name); err != nil {
		return err
	}
	var foID *uuid.UUID
	_ = tx.QueryRow(ctx, `SELECT fo.id FROM fulfillment_orders fo WHERE fo.order_id = $1 AND fo.location_id = $2 LIMIT 1`, orderID, locationID).Scan(&foID)
	if foID != nil {
		if _, err := tx.Exec(ctx, `INSERT INTO fulfillments (store_id, id, order_id, fulfillment_order_id, name, location_id, shipment_status, notify_customer, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, 'picked_up', false, $7)`, tx.StoreID(), fid, orderID, foID, name+"-F1", locationID, actorName(ctx)); err != nil {
			return err
		}
	}
	for _, l := range taken {
		if _, err := tx.Exec(ctx, `UPDATE order_lines SET fulfilled_quantity = quantity WHERE id = $1`, l.id); err != nil {
			return err
		}
		if foID != nil {
			tag, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines SET remaining = 0 WHERE fulfillment_order_id = $1 AND order_line_id = $2 AND remaining > 0`, *foID, l.id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() > 0 {
				if _, err := tx.Exec(ctx, `INSERT INTO fulfillment_lines (store_id, fulfillment_id, order_line_id, quantity) VALUES ($1, $2, $3, $4)`,
					tx.StoreID(), fid, l.id, l.qty); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders fo SET status = 'closed' WHERE fo.order_id = $1
		AND NOT EXISTS (SELECT 1 FROM fulfillment_order_lines l WHERE l.fulfillment_order_id = fo.id AND l.remaining > 0)`, orderID); err != nil {
		return err
	}
	return event(ctx, tx, orderID, "fulfilled", "Handed over at the till.", nil)
}

// minor parses a decimal amount ("12.50") into minor units.
func minor(v, currency string) int64 {
	n, err := parseAmount("total", v, currency)
	if err != nil {
		return 0
	}
	return n
}

// SendReceipt emails (and, with a phone, sends on WhatsApp when the store
// has it) a till sale's receipt: the order confirmation with its status page.
func (s *Service) SendReceipt(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, email, phone string) error {
	email, phone = strings.TrimSpace(email), strings.TrimSpace(phone)
	if email == "" && phone == "" {
		return fieldErr("email", "required", "Enter an email address or a phone number.")
	}
	if email != "" && (!strings.Contains(email, "@") || len(email) > 254) {
		return fieldErr("email", "invalid", "Enter a valid email address.")
	}
	var name, token, currency, locale string
	var total int64
	if err := tx.QueryRow(ctx, `SELECT name, token, currency, locale, total FROM orders WHERE id = $1`, orderID).
		Scan(&name, &token, &currency, &locale, &total); err != nil {
		return ErrNotFound
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: "order_confirmation", To: email, Phone: phone, Locale: locale,
		EventID: fmt.Sprintf("pos_receipt:%s:%d", orderID, now().UnixNano()), RelatedType: "order", RelatedID: orderID.String(),
		Link: s.statusURL(ctx, token), ButtonPath: "orders/" + token, Vars: map[string]string{"order": name, "total": display(total, currency)}})
}
