package orders

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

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
	ErrFONotFound          = errs.NotFound("fulfillment_order_not_found", "Fulfillment order not found.")
	ErrFulfillmentNotFound = errs.NotFound("fulfillment_not_found", "Fulfillment not found.")
	ErrOnHold              = errs.Conflict("fulfillment_on_hold", "Release the hold before fulfilling these items.")
	ErrNothingToFulfil     = errs.Conflict("nothing_to_fulfill", "There's nothing left to fulfill here.")
)

type FulfilLine struct {
	LineID   uuid.UUID `json:"line_id"`
	Quantity int64     `json:"quantity"`
}

type FulfilInput struct {
	FulfillmentOrderID uuid.UUID    `json:"fulfillment_order_id"`
	Lines              []FulfilLine `json:"lines"` // empty: everything remaining
	TrackingCompany    string       `json:"tracking_company"`
	TrackingNumber     string       `json:"tracking_number"`
	TrackingURL        string       `json:"tracking_url"`
	NotifyCustomer     bool         `json:"notify_customer"`
}

// Carriers Sooquna-style: a known company fills in the tracking link.
var carriers = map[string]string{
	"Aramex":      "https://www.aramex.com/track/results?ShipmentNumber=%s",
	"DHL Express": "https://www.dhl.com/en/express/tracking.html?AWB=%s",
	"FedEx":       "https://www.fedex.com/fedextrack/?trknbr=%s",
	"UPS":         "https://www.ups.com/track?tracknum=%s",
	"Qatar Post":  "https://www.qatarpost.qa/track?id=%s",
	"SMSA":        "https://www.smsaexpress.com/trackingdetails?tracknumbers=%s",
}

// Carriers lists the companies with automatic tracking links.
func Carriers() []string {
	return []string{"Aramex", "DHL Express", "FedEx", "Qatar Post", "SMSA", "UPS"}
}

func tracking(company, number, link string) (string, string, string, error) {
	company, number, link = clean(company, 100), clean(number, 100), strings.TrimSpace(link)
	if link == "" && number != "" {
		if f, ok := carriers[company]; ok {
			link = fmt.Sprintf(f, url.QueryEscape(number))
		}
	}
	if link != "" {
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(link) > 2000 {
			return "", "", "", fieldErr("tracking_url", "invalid", "Enter a full link, starting with https://.")
		}
	}
	return company, number, link, nil
}

// fo finds the order's fulfillment order and checks the caller may work at
// its location.
func fo(ctx context.Context, o *Order, id uuid.UUID) (*FulfillmentOrder, error) {
	for i := range o.FulfillmentOrders {
		f := &o.FulfillmentOrders[i]
		if f.ID != id {
			continue
		}
		if f.Location != nil && !authz.InScope(ctx, f.Location.ID) {
			return nil, ErrFONotFound
		}
		return f, nil
	}
	return nil, ErrFONotFound
}

// Fulfil ships (or hands over) items from one location. Rows are locked so
// concurrent fulfilments can't send more than was ordered.
func (s *Service) Fulfil(ctx context.Context, orderID uuid.UUID, in FulfilInput) (Order, error) {
	company, number, link, err := tracking(in.TrackingCompany, in.TrackingNumber, in.TrackingURL)
	if err != nil {
		return Order{}, err
	}
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		if o.State == "cancelled" {
			return ErrCancelled
		}
		f, err := fo(ctx, o, in.FulfillmentOrderID)
		if err != nil {
			return err
		}
		switch f.Status {
		case "on_hold":
			return ErrOnHold
		case "closed", "cancelled":
			return ErrNothingToFulfil
		}
		// Lock this location's lines, then take the quantities.
		rows, err := tx.Query(ctx, `SELECT order_line_id, remaining FROM fulfillment_order_lines WHERE fulfillment_order_id = $1
			ORDER BY order_line_id FOR UPDATE`, f.ID)
		if err != nil {
			return err
		}
		remaining := map[uuid.UUID]int64{}
		var order []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			var r int64
			if err := rows.Scan(&id, &r); err != nil {
				rows.Close()
				return err
			}
			remaining[id] = r
			order = append(order, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		take := map[uuid.UUID]int64{}
		if len(in.Lines) == 0 {
			for id, r := range remaining {
				if r > 0 {
					take[id] = r
				}
			}
		}
		for i, l := range in.Lines {
			r, ok := remaining[l.LineID]
			field := fmt.Sprintf("lines[%d].quantity", i)
			switch {
			case !ok:
				return fieldErr(fmt.Sprintf("lines[%d].line_id", i), "invalid", "This item isn't in this fulfillment.")
			case l.Quantity < 0 || l.Quantity+take[l.LineID] > r:
				return fieldErr(field, "too_many", fmt.Sprintf("Only %d left to fulfill.", r-take[l.LineID]))
			}
			if l.Quantity > 0 {
				take[l.LineID] += l.Quantity
			}
		}
		if len(take) == 0 {
			return ErrNothingToFulfil
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM fulfillments WHERE order_id = $1`, orderID).Scan(&n); err != nil {
			return err
		}
		fid := ids.New()
		shipment := ""
		switch f.DeliveryMethod {
		case "local_delivery":
			shipment = "out_for_delivery"
		case "pickup":
			shipment = "picked_up"
		}
		var loc *uuid.UUID
		if f.Location != nil {
			loc = &f.Location.ID
		}
		name := fmt.Sprintf("%s-F%d", o.Name, n+1)
		if _, err := tx.Exec(ctx, `INSERT INTO fulfillments (store_id, id, order_id, fulfillment_order_id, name, location_id, shipment_status,
			tracking_company, tracking_number, tracking_url, notify_customer, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			tx.StoreID(), fid, orderID, f.ID, name, loc, shipment, company, number, link, in.NotifyCustomer, actorName(ctx)); err != nil {
			return err
		}
		byLine := map[uuid.UUID]Line{}
		for _, l := range o.Lines {
			byLine[l.ID] = l
		}
		var stock []inventory.Line
		var units int64
		summary := &notify.Summary{}
		for _, id := range order {
			q := take[id]
			if q == 0 {
				continue
			}
			units += q
			if _, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines SET remaining = remaining - $3 WHERE fulfillment_order_id = $1 AND order_line_id = $2`,
				f.ID, id, q); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE order_lines SET fulfilled_quantity = fulfilled_quantity + $2 WHERE id = $1`, id, q); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO fulfillment_lines (store_id, fulfillment_id, order_line_id, quantity) VALUES ($1, $2, $3, $4)`,
				tx.StoreID(), fid, id, q); err != nil {
				return err
			}
			l := byLine[id]
			if l.InventoryItemID != nil && loc != nil {
				stock = append(stock, inventory.Line{ItemID: *l.InventoryItemID, LocationID: *loc, Qty: int(q)})
			}
			summary.Lines = append(summary.Lines, notify.SummaryLine{Title: l.Title, Detail: l.VariantTitle, Quantity: int(q), Image: l.Image})
		}
		if stock, err = liveItems(ctx, tx, stock); err != nil {
			return err
		}
		if len(stock) > 0 {
			if err := s.inventory.Fulfil(ctx, tx, orderID, stock); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = CASE WHEN (SELECT coalesce(sum(remaining), 0) FROM fulfillment_order_lines
			WHERE fulfillment_order_id = $1) = 0 THEN 'closed' ELSE 'in_progress' END::fulfillment_order_status WHERE id = $1`, f.ID); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, orderID); err != nil {
			return err
		}
		msg := fmt.Sprintf("%d item(s) were fulfilled", units)
		switch f.DeliveryMethod {
		case "pickup":
			msg = fmt.Sprintf("%d item(s) were picked up", units)
		case "local_delivery":
			msg = fmt.Sprintf("%d item(s) are out for delivery", units)
		}
		if f.Location != nil {
			msg += " from " + f.Location.Name
		}
		msg += "."
		if number != "" {
			msg += " Tracking: " + strings.TrimSpace(company+" "+number) + "."
		}
		if err := event(ctx, tx, orderID, "fulfilled", msg, map[string]any{"fulfillment_id": fid, "name": name}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.fulfilled", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"fulfillment": name, "units": units}}); err != nil {
			return err
		}
		if in.NotifyCustomer && f.DeliveryMethod != "pickup" {
			typ := "shipping_confirmation"
			if f.DeliveryMethod == "local_delivery" {
				typ = "out_for_delivery"
			}
			linkTo := o.StatusURL
			if link != "" {
				linkTo = link
			}
			if err := s.notify.Send(ctx, tx, notify.Email{Type: typ, To: o.Email, Phone: buyerPhone(o), Name: buyerName(o), Locale: o.Locale,
				EventID: typ + ":" + fid.String(), RelatedType: "order", RelatedID: orderID.String(), Link: linkTo, Summary: summary,
				ButtonPath: "orders/" + o.Token,
				Vars:       map[string]string{"order": o.Name, "carrier": company, "tracking": number}}); err != nil {
				return err
			}
		}
		if err := s.emitData(ctx, tx, "fulfillment.created", orderID, map[string]any{"fulfillment_id": fid}); err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT fulfillment_status::text FROM orders WHERE id = $1`, orderID).Scan(&status); err != nil {
			return err
		}
		if status == "partially_fulfilled" {
			if err := s.emit(ctx, tx, "order.partially_fulfilled", orderID); err != nil {
				return err
			}
		}
		return s.emitData(ctx, tx, "order.fulfilled", orderID, map[string]any{"fulfillment_status": status})
	})
}

// ReadyForPickup tells the buyer their pickup order is ready (Sooquna
// "Mark as ready for pickup"); handing it over is a fulfilment.
func (s *Service) ReadyForPickup(ctx context.Context, orderID, foID uuid.UUID, notifyCustomer bool) (Order, error) {
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		if o.State == "cancelled" {
			return ErrCancelled
		}
		f, err := fo(ctx, o, foID)
		if err != nil {
			return err
		}
		if f.DeliveryMethod != "pickup" {
			return errs.Conflict("not_pickup", "This isn't a pickup order.")
		}
		if f.Status != "open" {
			return errs.Conflict("not_open", "These items are already ready, handed over or on hold.")
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'in_progress' WHERE id = $1`, f.ID); err != nil {
			return err
		}
		where := ""
		if f.Location != nil {
			where = f.Location.Name
		}
		if err := event(ctx, tx, orderID, "ready_for_pickup", "Order was marked as ready for pickup at "+where+".", nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.ready_for_pickup", ResourceType: "order", ResourceID: orderID.String()}); err != nil {
			return err
		}
		if notifyCustomer {
			if err := s.notify.Send(ctx, tx, notify.Email{Type: "ready_for_pickup", To: o.Email, Phone: buyerPhone(o), Name: buyerName(o), Locale: o.Locale,
				EventID: "ready_for_pickup:" + f.ID.String(), RelatedType: "order", RelatedID: orderID.String(), Link: o.StatusURL, ButtonPath: "orders/" + o.Token,
				Vars: map[string]string{"order": o.Name, "location": where}}); err != nil {
				return err
			}
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	})
}

var shipmentStatuses = []string{"in_transit", "out_for_delivery", "attempted_delivery", "delivered", "failure"}

type ShipmentInput struct {
	ShipmentStatus  *string `json:"shipment_status"`
	TrackingCompany *string `json:"tracking_company"`
	TrackingNumber  *string `json:"tracking_number"`
	TrackingURL     *string `json:"tracking_url"`
	NotifyCustomer  bool    `json:"notify_customer"`
}

// UpdateFulfillment changes tracking or the delivery status (local delivery
// drivers, or a courier without an integration).
func (s *Service) UpdateFulfillment(ctx context.Context, orderID, fulfillmentID uuid.UUID, in ShipmentInput) (Order, error) {
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		return s.updateFulfillment(ctx, tx, o, fulfillmentID, in, true)
	})
}

// CourierUpdate is a courier's tracking update (14): the delivery status
// moves on and the customer hears about it, with no staff member involved.
// A status the fulfillment already has is a no-op.
func (s *Service) CourierUpdate(ctx context.Context, orderID, fulfillmentID uuid.UUID, status string) error {
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "Courier tracking"})
	// No staff member: every location, no permissions beyond this update.
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: current(ctx).ID, Kind: "system", ActorName: "Courier tracking"})
	return s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.load(ctx, tx, orderID, true)
		if err != nil {
			return err
		}
		for _, f := range o.Fulfillments {
			if f.ID == fulfillmentID && (f.ShipmentStatus == status || f.Status != "success") {
				return nil
			}
		}
		return s.updateFulfillment(ctx, tx, &o, fulfillmentID, ShipmentInput{ShipmentStatus: &status, NotifyCustomer: true}, false)
	})
}

// LoadSystem reads a whole order inside tx for the platform (invoices, the
// buyer's order page): every location, no staff member.
func (s *Service) LoadSystem(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Order, error) {
	ctx = authz.WithEffective(ctx, authz.Effective{StoreID: tx.StoreID(), Kind: "system", ActorName: "Sooquna"})
	return s.load(ctx, tx, id, false)
}

func (s *Service) updateFulfillment(ctx context.Context, tx db.TenantTx, o *Order, fulfillmentID uuid.UUID, in ShipmentInput, scoped bool) error {
	orderID := o.ID
	{
		var f *Fulfillment
		for i := range o.Fulfillments {
			if o.Fulfillments[i].ID == fulfillmentID {
				f = &o.Fulfillments[i]
			}
		}
		if f == nil || (scoped && f.Location != nil && !authz.InScope(ctx, f.Location.ID)) {
			return ErrFulfillmentNotFound
		}
		if f.Status != "success" {
			return errs.Conflict("fulfillment_cancelled", "This fulfillment was cancelled.")
		}
		company, number, link := f.TrackingCompany, f.TrackingNumber, f.TrackingURL
		trackingChanged := false
		if in.TrackingCompany != nil || in.TrackingNumber != nil || in.TrackingURL != nil {
			if in.TrackingCompany != nil {
				company = *in.TrackingCompany
			}
			if in.TrackingNumber != nil {
				number = *in.TrackingNumber
			}
			link = ""
			if in.TrackingURL != nil {
				link = *in.TrackingURL
			}
			var err error
			if company, number, link, err = tracking(company, number, link); err != nil {
				return err
			}
			trackingChanged = true
		}
		status := f.ShipmentStatus
		if in.ShipmentStatus != nil {
			if !oneOf(shipmentStatuses, *in.ShipmentStatus) {
				return fieldErr("shipment_status", "invalid", "Unknown delivery status.")
			}
			status = *in.ShipmentStatus
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillments SET shipment_status = $2, tracking_company = $3, tracking_number = $4, tracking_url = $5
			WHERE id = $1`, f.ID, status, company, number, link); err != nil {
			return err
		}
		var email string
		switch {
		case status != f.ShipmentStatus:
			label := strings.ReplaceAll(status, "_", " ")
			if err := event(ctx, tx, orderID, "shipment_"+status, f.Name+" is "+label+".", map[string]any{"fulfillment_id": f.ID}); err != nil {
				return err
			}
			switch status {
			case "out_for_delivery":
				email = "out_for_delivery"
			case "delivered":
				email = "delivered"
			}
		case trackingChanged:
			if err := event(ctx, tx, orderID, "tracking_updated", "Tracking for "+f.Name+" was updated.", map[string]any{"fulfillment_id": f.ID}); err != nil {
				return err
			}
			email = "shipping_update"
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.fulfillment_updated", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"fulfillment": f.Name, "shipment_status": status}}); err != nil {
			return err
		}
		if email != "" && in.NotifyCustomer {
			linkTo := o.StatusURL
			if link != "" && email == "shipping_update" {
				linkTo = link
			}
			if err := s.notify.Send(ctx, tx, notify.Email{Type: email, To: o.Email, Phone: buyerPhone(o), ButtonPath: "orders/" + o.Token, Name: buyerName(o), Locale: o.Locale,
				EventID: email + ":" + f.ID.String() + ":" + status + ":" + number, RelatedType: "order", RelatedID: orderID.String(), Link: linkTo,
				Vars: map[string]string{"order": o.Name, "carrier": company, "tracking": number}}); err != nil {
				return err
			}
		}
		if err := s.emitData(ctx, tx, "fulfillment.updated", orderID, map[string]any{"fulfillment_id": f.ID}); err != nil {
			return err
		}
		if status != f.ShipmentStatus {
			if err := s.emitData(ctx, tx, "fulfillment_event.created", orderID, map[string]any{"fulfillment_id": f.ID, "order_id": orderID,
				"status": status, "happened_at": time.Now().UTC()}); err != nil {
				return err
			}
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	}
}

// CancelFulfillment undoes a fulfilment: the items are waiting to ship again
// and their stock is committed again.
func (s *Service) CancelFulfillment(ctx context.Context, orderID, fulfillmentID uuid.UUID) (Order, error) {
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		if o.State == "cancelled" {
			return ErrCancelled
		}
		var f *Fulfillment
		for i := range o.Fulfillments {
			if o.Fulfillments[i].ID == fulfillmentID {
				f = &o.Fulfillments[i]
			}
		}
		if f == nil || (f.Location != nil && !authz.InScope(ctx, f.Location.ID)) {
			return ErrFulfillmentNotFound
		}
		if f.Status != "success" {
			return errs.Conflict("fulfillment_cancelled", "This fulfillment is already cancelled.")
		}
		byLine := map[uuid.UUID]Line{}
		for _, l := range o.Lines {
			byLine[l.ID] = l
		}
		var stock []inventory.Change
		for _, fl := range f.Lines {
			l := byLine[fl.LineID]
			// Units refunded since can't go back to waiting.
			q := min(fl.Quantity, l.Quantity-l.RefundedQuantity-(l.FulfilledQuantity-fl.Quantity))
			if _, err := tx.Exec(ctx, `UPDATE order_lines SET fulfilled_quantity = fulfilled_quantity - $2 WHERE id = $1`, l.ID, fl.Quantity); err != nil {
				return err
			}
			if q <= 0 {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE fulfillment_order_lines SET remaining = remaining + $3 WHERE fulfillment_order_id = $1 AND order_line_id = $2`,
				f.FulfillmentOrderID, l.ID, q); err != nil {
				return err
			}
			if l.InventoryItemID != nil && f.Location != nil {
				stock = append(stock, inventory.Change{ItemID: *l.InventoryItemID, LocationID: f.Location.ID, State: inventory.Committed, Delta: int(q),
					Reason: "other", RefType: "order", RefID: orderID.String(), Note: "Fulfillment " + f.Name + " cancelled"})
			}
		}
		if len(stock) > 0 {
			lines := make([]inventory.Line, len(stock))
			for i, c := range stock {
				lines[i] = inventory.Line{ItemID: c.ItemID, LocationID: c.LocationID, Qty: c.Delta}
			}
			live, err := liveItems(ctx, tx, lines)
			if err != nil {
				return err
			}
			keep := map[uuid.UUID]bool{}
			for _, l := range live {
				keep[l.ItemID] = true
			}
			var changes []inventory.Change
			for _, c := range stock {
				if keep[c.ItemID] {
					changes = append(changes, c)
				}
			}
			if _, err := s.inventory.Apply(ctx, tx, changes); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillments SET status = 'cancelled' WHERE id = $1`, f.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = CASE
			WHEN (SELECT coalesce(sum(remaining), 0) FROM fulfillment_order_lines WHERE fulfillment_order_id = $1) = 0 THEN 'closed'
			WHEN EXISTS (SELECT 1 FROM fulfillments WHERE fulfillment_order_id = $1 AND status = 'success') THEN 'in_progress'
			ELSE 'open' END::fulfillment_order_status WHERE id = $1 AND status <> 'on_hold'`, f.FulfillmentOrderID); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, orderID); err != nil {
			return err
		}
		if err := event(ctx, tx, orderID, "fulfillment_cancelled", "Fulfillment "+f.Name+" was cancelled.", map[string]any{"fulfillment_id": f.ID}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.fulfillment_cancelled", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"fulfillment": f.Name}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	})
}

var holdReasons = []string{"awaiting_payment", "high_risk", "incorrect_address", "inventory_out_of_stock", "other"}

// HoldReasonAwaitingConfirmation: cash on delivery orders the customer
// hasn't confirmed yet (store feature "cod_confirmation"). Set by the
// platform, not offered to staff.
const HoldReasonAwaitingConfirmation = "awaiting_confirmation"

// HoldOpenIn puts every open fulfillment order on hold inside tx (store
// features acting for the platform). It returns how many it held.
func (s *Service) HoldOpenIn(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, reason, message string) (int, error) {
	tag, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'on_hold', hold_reason = $2 WHERE order_id = $1 AND status IN ('open', 'in_progress')`,
		orderID, reason)
	if err != nil || tag.RowsAffected() == 0 {
		return 0, err
	}
	if err := refreshStatuses(ctx, tx, orderID); err != nil {
		return 0, err
	}
	if err := event(ctx, tx, orderID, "hold", message, map[string]any{"reason": reason}); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), s.emit(ctx, tx, "order.updated", orderID)
}

// ReleaseHoldsIn lets fulfilment continue where the platform held it for
// reason.
func (s *Service) ReleaseHoldsIn(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, reason, message string) error {
	tag, err := tx.Exec(ctx, `UPDATE fulfillment_orders f SET hold_reason = NULL, status = CASE
		WHEN EXISTS (SELECT 1 FROM fulfillments x WHERE x.fulfillment_order_id = f.id AND x.status = 'success') THEN 'in_progress' ELSE 'open' END::fulfillment_order_status
		WHERE f.order_id = $1 AND f.status = 'on_hold' AND f.hold_reason = $2`, orderID, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if err := refreshStatuses(ctx, tx, orderID); err != nil {
			return err
		}
	}
	if err := event(ctx, tx, orderID, "hold_released", message, map[string]any{"reason": reason}); err != nil {
		return err
	}
	return s.emit(ctx, tx, "order.updated", orderID)
}

// TimelineIn adds an entry to the order's timeline inside tx.
func (s *Service) TimelineIn(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, kind, message string, data map[string]any) error {
	return event(ctx, tx, orderID, kind, message, data)
}

// Hold pauses fulfilment at a location (Sooquna "Hold fulfillment").
func (s *Service) Hold(ctx context.Context, orderID, foID uuid.UUID, reason, note string) (Order, error) {
	if !oneOf(holdReasons, reason) {
		return Order{}, fieldErr("reason", "invalid", "Choose a reason.")
	}
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		if o.State == "cancelled" {
			return ErrCancelled
		}
		f, err := fo(ctx, o, foID)
		if err != nil {
			return err
		}
		if f.Status != "open" && f.Status != "in_progress" {
			return errs.Conflict("cannot_hold", "Only items waiting to be fulfilled can be put on hold.")
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET status = 'on_hold', hold_reason = $2 WHERE id = $1`, f.ID, reason); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, orderID); err != nil {
			return err
		}
		msg := "Fulfillment was put on hold (" + strings.ReplaceAll(reason, "_", " ") + ")."
		if n := clean(note, 500); n != "" {
			msg += " " + n
		}
		if err := event(ctx, tx, orderID, "hold", msg, map[string]any{"reason": reason}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.fulfillment_held", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"reason": reason}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	})
}

// ReleaseHold lets fulfilment continue.
func (s *Service) ReleaseHold(ctx context.Context, orderID, foID uuid.UUID) (Order, error) {
	return s.mutate(ctx, authz.OrdersFulfill, orderID, nil, func(tx db.TenantTx, o *Order) error {
		f, err := fo(ctx, o, foID)
		if err != nil {
			return err
		}
		if f.Status != "on_hold" {
			return errs.Conflict("not_on_hold", "This fulfillment isn't on hold.")
		}
		if _, err := tx.Exec(ctx, `UPDATE fulfillment_orders SET hold_reason = NULL, status = CASE
			WHEN EXISTS (SELECT 1 FROM fulfillments WHERE fulfillment_order_id = $1 AND status = 'success') THEN 'in_progress' ELSE 'open' END::fulfillment_order_status
			WHERE id = $1`, f.ID); err != nil {
			return err
		}
		if err := refreshStatuses(ctx, tx, orderID); err != nil {
			return err
		}
		if err := event(ctx, tx, orderID, "hold_released", "Fulfillment hold was released.", nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "order.fulfillment_released", ResourceType: "order", ResourceID: orderID.String()}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "order.updated", orderID)
	})
}
