package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// ---------- order history ----------

type orderRow struct {
	ID          uuid.UUID
	Name        string
	Date        time.Time
	Total       string
	Status      string // the buyer-facing status key
	Items       int64
	Image       string
	Cancelled   bool
	PaymentNote string
}

func (s *Service) myOrders(ctx context.Context, tx db.TenantTx, customerID uuid.UUID) ([]orderRow, error) {
	rows, err := tx.Query(ctx, `SELECT o.id, o.name, o.processed_at, o.total, o.currency, o.financial_status::text, o.fulfillment_status::text,
		  o.cancelled_at IS NOT NULL, coalesce((SELECT sum(quantity) FROM order_lines l WHERE l.order_id = o.id), 0),
		  coalesce((SELECT l.image FROM order_lines l WHERE l.order_id = o.id ORDER BY l.position LIMIT 1), ''),
		  EXISTS (SELECT 1 FROM fulfillments f WHERE f.order_id = o.id AND f.status = 'success' AND f.shipment_status = 'delivered')
		FROM orders o WHERE o.customer_id = $1 ORDER BY o.processed_at DESC LIMIT 100`, customerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orderRow
	for rows.Next() {
		var o orderRow
		var total int64
		var cur, fin, ful string
		var delivered bool
		if err := rows.Scan(&o.ID, &o.Name, &o.Date, &total, &cur, &fin, &ful, &o.Cancelled, &o.Items, &o.Image, &delivered); err != nil {
			return nil, err
		}
		o.Total = formatMoney(total, cur)
		o.Status = listStatus(fin, ful, o.Cancelled, delivered)
		out = append(out, o)
	}
	return out, rows.Err()
}

func listStatus(financial, fulfillment string, cancelled, delivered bool) string {
	switch {
	case cancelled:
		return "cancelled"
	case financial == "refunded":
		return "refunded"
	case delivered && fulfillment == "fulfilled":
		return "delivered"
	case fulfillment == "fulfilled":
		return "shipped"
	case fulfillment == "partially_fulfilled":
		return "partially_shipped"
	case fulfillment == "on_hold":
		return "on_hold"
	}
	return "confirmed"
}

func (s *Service) httpOrders(w http.ResponseWriter, r *http.Request) {
	p := s.basePage(r, "orders.title")
	p.Active = "orders"
	ctx := r.Context()
	var list []orderRow
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		list, err = s.myOrders(ctx, tx, sessionOf(r).CustomerID)
		return err
	})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p.Data = list
	render(w, "orders.html", p)
}

// ---------- the order page ----------

type lineView struct {
	Title, Variant, Image, Total, URL string
	Quantity, Refunded                int64
	VariantID                         string
	Discounted                        bool
	OriginalTotal                     string
}

type step struct {
	Key  string
	Done bool
	At   *time.Time
}

type shipmentView struct {
	Name, Status, Company, Number, URL string
	Date                               time.Time
	Items                              []lineView
}

type totalRow struct {
	Key, Value string
	Strong     bool
}

type orderView struct {
	ID, Name, Token  string
	Date             time.Time
	Status           string
	Steps            []step
	Cancelled        bool
	CancelReason     string
	Lines            []lineView
	Shipments        []shipmentView
	Totals           []totalRow
	Shipping         []string
	Billing          []string
	DeliveryMethod   string
	DeliveryTitle    string
	PaymentMethod    string
	FinancialStatus  string
	Outstanding      string
	Email, Phone     string
	Invoices         []checkout.InvoiceLink
	Panels           []*Panel
	CanReorder       bool
	ReorderItemsJSON string
	Owner            bool // the signed-in customer's own order
}

func countryNamer(lang string) func(string) string {
	names := display.Regions(language.Make(lang))
	return func(code string) string {
		if reg, err := language.ParseRegion(code); err == nil {
			if n := names.Name(reg); n != "" {
				return n
			}
		}
		return code
	}
}

func addrLines(raw json.RawMessage, lang string) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var a address.Address
	if json.Unmarshal(raw, &a) != nil {
		return nil
	}
	out := a.Lines(lang, countryNamer(lang))
	if a.Phone != "" {
		out = append(out, a.Phone)
	}
	return out
}

// amount re-renders an order's decimal string with its currency.
func amount(v, cur string) string {
	m, err := money.Parse(v, cur)
	if err != nil {
		return v
	}
	return formatMoney(m.Amount, cur)
}

func isZero(v, cur string) bool {
	m, err := money.Parse(v, cur)
	return err == nil && m.Amount == 0
}

func (s *Service) orderView(ctx context.Context, tx db.TenantTx, o orders.Order, v *Viewer, set features.Set) orderView {
	cur := o.Currency
	ov := orderView{ID: o.ID.String(), Name: o.Name, Token: o.Token, Date: o.ProcessedAt, Cancelled: o.CancelledAt != nil, CancelReason: o.CancelReason,
		DeliveryMethod: o.DeliveryMethod, DeliveryTitle: o.DeliveryTitle, PaymentMethod: o.PaymentMethod, FinancialStatus: o.FinancialStatus,
		Email: o.Email, Phone: o.Phone, Owner: v.CustomerID != nil}
	if !isZero(o.Outstanding, cur) {
		ov.Outstanding = amount(o.Outstanding, cur)
	}
	byLine := map[uuid.UUID]orders.Line{}
	var reorder []map[string]any
	for _, l := range o.Lines {
		byLine[l.ID] = l
		lv := lineView{Title: l.Title, Variant: l.VariantTitle, Image: l.Image, Quantity: l.Quantity, Refunded: l.RefundedQuantity, Total: amount(l.Total, cur)}
		if !isZero(l.TotalDiscount, cur) {
			lv.Discounted = true
			if m, err := money.Parse(l.OriginalPrice, cur); err == nil {
				lv.OriginalTotal = formatMoney(m.Amount*l.Quantity, cur)
			}
		}
		if l.VariantID != nil {
			lv.VariantID = l.VariantID.String()
			if !l.GiftCard {
				reorder = append(reorder, map[string]any{"id": l.VariantID.String(), "quantity": l.Quantity})
			}
		}
		ov.Lines = append(ov.Lines, lv)
	}
	// Shipments: what's on its way and how to track it.
	for _, f := range o.Fulfillments {
		if f.Status != "success" {
			continue
		}
		sv := shipmentView{Name: f.Name, Status: cmpOr(f.ShipmentStatus, "shipped"), Company: f.TrackingCompany, Number: f.TrackingNumber, URL: f.TrackingURL, Date: f.CreatedAt}
		for _, fl := range f.Lines {
			if l, ok := byLine[fl.LineID]; ok {
				sv.Items = append(sv.Items, lineView{Title: l.Title, Variant: l.VariantTitle, Image: l.Image, Quantity: fl.Quantity})
			}
		}
		ov.Shipments = append(ov.Shipments, sv)
	}
	ov.Status, ov.Steps = progress(o)
	// Totals.
	add := func(key, v string, strong bool) {
		if strong || !isZero(v, cur) {
			ov.Totals = append(ov.Totals, totalRow{Key: key, Value: amount(v, cur), Strong: strong})
		}
	}
	add("totals.subtotal", o.Subtotal, false)
	if !isZero(o.OrderDiscount, cur) {
		ov.Totals = append(ov.Totals, totalRow{Key: "totals.discount", Value: "-" + amount(o.OrderDiscount, cur)})
	}
	if o.DeliveryMethod != "pickup" && o.DeliveryMethod != "none" {
		ov.Totals = append(ov.Totals, totalRow{Key: "totals.shipping", Value: amount(o.TotalShipping, cur)})
	}
	if !o.TaxesIncluded {
		add("totals.tax", o.TotalTax, false)
	}
	add("totals.tip", o.Tip, false)
	add("totals.fee", o.PaymentFee, false)
	add("totals.total", o.Total, true)
	if !isZero(o.TotalRefunded, cur) {
		ov.Totals = append(ov.Totals, totalRow{Key: "totals.refunded", Value: "-" + amount(o.TotalRefunded, cur)})
	}
	ov.Shipping = addrLines(o.ShippingAddress, v.Lang)
	ov.Billing = addrLines(o.BillingAddress, v.Lang)
	if strings.Join(ov.Billing, "|") == strings.Join(ov.Shipping, "|") {
		ov.Billing = nil // "same as shipping"
	}
	if s.invoices != nil {
		ov.Invoices = s.invoices(ctx, tx, o.ID)
	}
	if set.On(features.Reorder) && len(reorder) > 0 && !ov.Cancelled {
		ov.CanReorder = true
		b, _ := json.Marshal(reorder)
		ov.ReorderItemsJSON = string(b)
	}
	for _, panel := range s.panels {
		if p := panel(ctx, tx, set, o, v); p != nil {
			ov.Panels = append(ov.Panels, p)
		}
	}
	sort.SliceStable(ov.Panels, func(i, j int) bool { return ov.Panels[i].Order < ov.Panels[j].Order })
	return ov
}

// progress is the buyer's status and the steps toward delivery (Sooquna's
// order status timeline): confirmed → on its way → out for delivery →
// delivered; pickup: confirmed → ready → picked up.
func progress(o orders.Order) (string, []step) {
	confirmed := o.ProcessedAt
	if o.CancelledAt != nil {
		return "cancelled", []step{{Key: "confirmed", Done: true, At: &confirmed}, {Key: "cancelled", Done: true, At: o.CancelledAt}}
	}
	var shippedAt, outAt, deliveredAt *time.Time
	allDelivered := len(o.Fulfillments) > 0
	for i := range o.Fulfillments {
		f := o.Fulfillments[i]
		if f.Status != "success" {
			continue
		}
		at := f.CreatedAt
		if shippedAt == nil || at.Before(*shippedAt) {
			shippedAt = &at
		}
		switch f.ShipmentStatus {
		case "out_for_delivery", "attempted_delivery":
			outAt = &at
			allDelivered = false
		case "delivered":
			deliveredAt = &at
		default:
			allDelivered = false
		}
	}
	fulfilled := o.FulfillmentStatus == "fulfilled"
	if o.DeliveryMethod == "pickup" {
		ready := false
		for _, fo := range o.FulfillmentOrders {
			if fo.DeliveryMethod == "pickup" && fo.Status == "in_progress" {
				ready = true
			}
		}
		status := "confirmed"
		switch {
		case fulfilled:
			status = "picked_up"
		case ready:
			status = "ready_for_pickup"
		}
		return status, []step{{Key: "confirmed", Done: true, At: &confirmed}, {Key: "ready_for_pickup", Done: ready || fulfilled},
			{Key: "picked_up", Done: fulfilled, At: shippedAt}}
	}
	status := "confirmed"
	switch {
	case fulfilled && allDelivered:
		status = "delivered"
	case outAt != nil:
		status = "out_for_delivery"
	case fulfilled:
		status = "shipped"
	case o.FulfillmentStatus == "partially_fulfilled":
		status = "partially_shipped"
	}
	steps := []step{{Key: "confirmed", Done: true, At: &confirmed}, {Key: "shipped", Done: shippedAt != nil, At: shippedAt},
		{Key: "out_for_delivery", Done: outAt != nil || status == "delivered", At: outAt}, {Key: "delivered", Done: status == "delivered", At: deliveredAt}}
	return status, steps
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var errNoOrder = errors.New("order not found")

// orderByToken loads an order by its private status-page token.
func (s *Service) orderByToken(ctx context.Context, tx db.TenantTx, token string) (orders.Order, error) {
	if token == "" || len(token) > 200 {
		return orders.Order{}, errNoOrder
	}
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM orders WHERE token = $1`, token).Scan(&id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return orders.Order{}, errNoOrder
		}
		return orders.Order{}, err
	}
	return s.orders.LoadSystem(ctx, tx, id)
}

func (s *Service) renderOrder(w http.ResponseWriter, r *http.Request, load func(ctx context.Context, tx db.TenantTx) (orders.Order, *Viewer, error)) {
	p := s.basePage(r, "order.title")
	p.Active = "orders"
	ctx := r.Context()
	var view orderView
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		o, v, err := load(ctx, tx)
		if err != nil {
			return err
		}
		v.Lang = p.Lang
		v.Token = o.Token
		v.Request = r
		var set features.Set
		if s.features != nil {
			if set, err = s.features.Enabled(ctx, tx); err != nil {
				return err
			}
		}
		view = s.orderView(ctx, tx, o, v, set)
		if s.checkout != nil {
			p.Apps = s.checkout.OrderStatusApps(ctx, tx, o.Token, orderAppsData(p, o))
		}
		return nil
	})
	if errors.Is(err, errNoOrder) {
		w.WriteHeader(http.StatusNotFound)
		p.Title = p.T("order.not_found")
		render(w, "notfound.html", p)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p.Title = p.T("order.title_name", "name", view.Name)
	p.Data = view
	render(w, "order.html", p)
}

// httpOrderStatus is the order status page anyone with the link sees
// (emails link here).
func (s *Service) httpOrderStatus(w http.ResponseWriter, r *http.Request) {
	token := chi.URLParam(r, "token")
	s.renderOrder(w, r, func(ctx context.Context, tx db.TenantTx) (orders.Order, *Viewer, error) {
		o, err := s.orderByToken(ctx, tx, token)
		v := &Viewer{}
		if sess, ok := s.session(r); ok && o.Customer != nil && o.Customer.ID == sess.CustomerID {
			v.CustomerID = &sess.CustomerID
		}
		return o, v, err
	})
}

// httpAccountOrder is one of the signed-in customer's own orders.
func (s *Service) httpAccountOrder(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	sess := sessionOf(r)
	s.renderOrder(w, r, func(ctx context.Context, tx db.TenantTx) (orders.Order, *Viewer, error) {
		if err != nil {
			return orders.Order{}, nil, errNoOrder
		}
		o, err := s.orders.LoadSystem(ctx, tx, id)
		if err != nil || o.Customer == nil || o.Customer.ID != sess.CustomerID {
			return orders.Order{}, nil, errNoOrder // someone else's order looks like no order
		}
		return o, &Viewer{CustomerID: &sess.CustomerID}, nil
	})
}

// orderAppsData is the order snapshot checkout UI extensions get on the
// order status page. Amounts are integers in minor units, as on checkout.
func orderAppsData(p page, o orders.Order) map[string]any {
	minor := func(v string) int64 {
		m, err := money.Parse(v, o.Currency)
		if err != nil {
			return 0
		}
		return m.Amount
	}
	lines := make([]map[string]any, 0, len(o.Lines))
	for _, l := range o.Lines {
		lines = append(lines, map[string]any{"id": l.ID, "quantity": l.Quantity, "title": l.Title, "variant_title": l.VariantTitle,
			"product_id": l.ProductID, "variant_id": l.VariantID, "sku": l.SKU, "image": l.Image, "unit_price": minor(l.Price),
			"total": minor(l.Total), "properties": l.Properties})
	}
	attrs := o.Attributes
	if attrs == nil {
		attrs = map[string]string{}
	}
	return map[string]any{
		"shop":   map[string]any{"handle": p.Store.Handle, "name": p.Store.Name},
		"locale": p.Lang,
		"order": map[string]any{"id": o.ID, "name": o.Name, "currency": o.Currency, "lines": lines, "item_count": o.ItemCount,
			"subtotal": minor(o.Subtotal), "shipping_total": minor(o.TotalShipping), "tax": minor(o.TotalTax), "total": minor(o.Total),
			"financial_status": o.FinancialStatus, "fulfillment_status": o.FulfillmentStatus, "cancelled": o.CancelledAt != nil,
			"delivery_method": o.DeliveryMethod, "attributes": attrs, "processed_at": o.ProcessedAt},
	}
}
