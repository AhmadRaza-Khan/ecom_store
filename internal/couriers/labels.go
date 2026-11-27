package couriers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
)

var (
	ErrShipmentNotFound = errs.NotFound("shipment_not_found", "Shipment not found.")
	ErrNoAddress        = errs.Invalid("no_shipping_address", "This order has no shipping address.")
)

// ---------- what a label needs ----------

type PackageView struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	LengthCm float64   `json:"length_cm"`
	WidthCm  float64   `json:"width_cm"`
	HeightCm float64   `json:"height_cm"`
	Grams    int64     `json:"grams"` // empty
	Default  bool      `json:"is_default"`
}

type CarrierOption struct {
	Carrier  string    `json:"carrier"`
	Name     string    `json:"name"`
	TestMode bool      `json:"test_mode"`
	Services []Product `json:"services"` // for this route
	COD      bool      `json:"cod"`
	Rates    bool      `json:"rates"`
}

type LabelOptions struct {
	Carriers   []CarrierOption `json:"carriers"`
	Packages   []PackageView   `json:"packages"`
	ItemsGrams int64           `json:"items_grams"`
	COD        string          `json:"cod"` // the order's outstanding cash-on-delivery amount
	Currency   string          `json:"currency"`
	From       string          `json:"from"`
	To         string          `json:"to"`
}

// labelJob is everything gathered for one fulfillment order's label.
type labelJob struct {
	order    orders.Order
	fo       orders.FulfillmentOrder
	from, to Party
	items    []Item
	value    int64
	grams    int64
	cod      int64
	ship     int64
}

func parseMinor(v, currency string) int64 {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil {
		return 0
	}
	return m.Amount
}

func (s *Service) job(ctx context.Context, orderID, foID uuid.UUID) (labelJob, error) {
	var j labelJob
	o, err := s.orders.Get(ctx, orderID)
	if err != nil {
		return j, err
	}
	j.order = o
	i := slices.IndexFunc(o.FulfillmentOrders, func(f orders.FulfillmentOrder) bool { return f.ID == foID })
	if i < 0 {
		return j, orders.ErrFONotFound
	}
	j.fo = o.FulfillmentOrders[i]
	if j.fo.Location != nil && !authz.InScope(ctx, j.fo.Location.ID) {
		return j, orders.ErrFONotFound
	}
	if j.fo.DeliveryMethod != "shipping" && j.fo.DeliveryMethod != "" {
		return j, errs.Invalid("not_shipping", "Labels are for orders that are shipped, not delivered locally or picked up.")
	}
	var to address.Address
	if len(o.ShippingAddress) == 0 || json.Unmarshal(o.ShippingAddress, &to) != nil || to.CountryCode == "" {
		return j, ErrNoAddress
	}
	j.to = Party{Name: strings.TrimSpace(to.FirstName + " " + to.LastName), Company: to.Company, Phone: cmpOr(to.Phone, o.Phone), Email: o.Email,
		Address1: to.Address1, Address2: to.Address2, City: to.City, Province: to.ProvinceCode, Zip: to.Zip, Country: strings.ToUpper(to.CountryCode), Lat: to.Latitude, Lng: to.Longitude}
	j.to.Address1, j.to.Address2 = streetLines(to)
	lines := map[uuid.UUID]orders.Line{}
	for _, l := range o.Lines {
		lines[l.ID] = l
	}
	for _, fl := range j.fo.Lines {
		l, ok := lines[fl.LineID]
		if !ok || fl.Remaining <= 0 || !l.RequiresShipping {
			continue
		}
		title := l.Title
		if l.VariantTitle != "" {
			title += " - " + l.VariantTitle
		}
		price := parseMinor(l.Price, o.Currency)
		j.items = append(j.items, Item{Title: title, SKU: l.SKU, Quantity: fl.Remaining, UnitPrice: price, WeightGrams: l.WeightGrams})
		j.value += price * fl.Remaining
		j.grams += l.WeightGrams * fl.Remaining
	}
	if len(j.items) == 0 {
		return j, errs.Conflict("nothing_to_ship", "There's nothing left to ship from this location.")
	}
	if o.PaymentMethod == "cod" {
		j.cod = parseMinor(o.Outstanding, o.Currency)
	}
	j.ship = parseMinor(o.TotalShipping, o.Currency)
	sc := current(ctx)
	j.from = Party{Name: sc.Name, Company: sc.Name}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var raw []byte
		var name, phone string
		q := `SELECT name, address, phone FROM locations WHERE is_active ORDER BY position LIMIT 1`
		args := []any{}
		if j.fo.Location != nil {
			q, args = `SELECT name, address, phone FROM locations WHERE id = $1`, []any{j.fo.Location.ID}
		}
		if err := tx.QueryRow(ctx, q, args...).Scan(&name, &raw, &phone); err != nil {
			return err
		}
		var a address.Address
		_ = json.Unmarshal(raw, &a)
		j.from.Phone, j.from.City = phone, a.City
		j.from.Address1, j.from.Address2 = streetLines(a)
		j.from.Province, j.from.Zip, j.from.Country, j.from.Lat, j.from.Lng = a.ProvinceCode, a.Zip, strings.ToUpper(a.CountryCode), a.Latitude, a.Longitude
		return nil
	})
	if j.from.Country == "" || j.from.City == "" {
		return j, errs.Invalid("no_location_address", "Add the full address of the location you ship from (Settings > Locations): couriers collect from there.")
	}
	return j, err
}

// streetLines is the address's two street lines, with the regional fields
// (Qatar's zone, street and building, Saudi Arabia's national address…)
// added in English: on the second line, or the first when the merchant made
// the address line optional and it's empty.
func streetLines(a address.Address) (string, string) {
	regional := a.RegionalLine("en")
	switch {
	case regional == "":
		return a.Address1, a.Address2
	case a.Address1 == "":
		return regional, a.Address2
	case a.Address2 == "":
		return a.Address1, regional
	}
	return a.Address1, a.Address2 + ", " + regional
}

func loadPackages(ctx context.Context, tx db.TenantTx) ([]PackageView, error) {
	rows, err := tx.Query(ctx, `SELECT id, name, length, width, height, unit, coalesce(weight_grams, 0), is_default FROM shipping_packages
		ORDER BY is_default DESC, created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PackageView{}
	for rows.Next() {
		var p PackageView
		var unit string
		if err := rows.Scan(&p.ID, &p.Name, &p.LengthCm, &p.WidthCm, &p.HeightCm, &unit, &p.Grams, &p.Default); err != nil {
			return nil, err
		}
		if unit == "in" {
			p.LengthCm, p.WidthCm, p.HeightCm = p.LengthCm*2.54, p.WidthCm*2.54, p.HeightCm*2.54
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Service) servicesFor(name string, from, to string) []Product {
	var out []Product
	for _, sv := range s.carriers[name].Info().Services {
		if (from == to && sv.Domestic) || (from != to && sv.International) {
			out = append(out, sv)
		}
	}
	return out
}

// Options lists the couriers, services and packages for a label.
func (s *Service) Options(ctx context.Context, orderID, foID uuid.UUID) (LabelOptions, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return LabelOptions{}, err
	}
	j, err := s.job(ctx, orderID, foID)
	if err != nil {
		return LabelOptions{}, err
	}
	out := LabelOptions{Carriers: []CarrierOption{}, ItemsGrams: j.grams, Currency: j.order.Currency, COD: "",
		From: strings.TrimSpace(j.from.City + ", " + j.from.Country), To: strings.TrimSpace(j.to.City + ", " + j.to.Country)}
	if j.cod > 0 {
		out.COD = decimalOf(j.cod, j.order.Currency)
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		as, err := loadAccounts(ctx, tx)
		if err != nil {
			return err
		}
		for _, name := range carrierOrder {
			a, ok := as[name]
			if !ok || !a.Enabled || len(a.credsEnc) == 0 {
				continue
			}
			info := s.carriers[name].Info()
			if (!slices.Contains(info.Countries, "*") && !slices.Contains(info.Countries, j.from.Country)) || !s.platformAllows(ctx, name, j.from.Country) {
				continue
			}
			sv := s.servicesFor(name, j.from.Country, j.to.Country)
			if len(sv) == 0 {
				continue
			}
			out.Carriers = append(out.Carriers, CarrierOption{Carrier: name, Name: info.Name, TestMode: testMode(ctx, a), Services: sv, COD: info.COD,
				Rates: info.Rates})
		}
		out.Packages, err = loadPackages(ctx, tx)
		return err
	})
	return out, err
}

func decimalOf(minorUnits int64, currency string) string {
	m, err := money.New(minorUnits, currency)
	if err != nil {
		return strconv.FormatInt(minorUnits, 10)
	}
	return m.Decimal()
}

// LabelInput is a label purchase from the order page.
type LabelInput struct {
	FulfillmentOrderID uuid.UUID  `json:"fulfillment_order_id"`
	Carrier            string     `json:"carrier"`
	Service            string     `json:"service"`
	PackageID          *uuid.UUID `json:"package_id"`
	WeightKg           string     `json:"weight_kg"` // total; empty: items + package
	CollectCOD         bool       `json:"collect_cod"`
	NotifyCustomer     bool       `json:"notify_customer"`
}

func (s *Service) parcel(ctx context.Context, j labelJob, in LabelInput) (Parcel, error) {
	p := Parcel{LengthCm: 20, WidthCm: 15, HeightCm: 10}
	var pkgGrams int64
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		pkgs, err := loadPackages(ctx, tx)
		if err != nil {
			return err
		}
		for _, k := range pkgs {
			if (in.PackageID != nil && k.ID == *in.PackageID) || (in.PackageID == nil && k.Default) {
				p.LengthCm, p.WidthCm, p.HeightCm, pkgGrams = k.LengthCm, k.WidthCm, k.HeightCm, k.Grams
				return nil
			}
		}
		if in.PackageID != nil {
			return errs.Invalid("package_not_found", "Choose one of your saved packages.")
		}
		return nil
	}); err != nil {
		return p, err
	}
	p.WeightGrams = j.grams + pkgGrams
	if w := strings.TrimSpace(in.WeightKg); w != "" {
		f, err := strconv.ParseFloat(w, 64)
		if err != nil || f <= 0 || f > 1000 {
			return p, fieldErr("weight_kg", "invalid", "Enter the parcel's weight in kg, like 1.5.")
		}
		p.WeightGrams = int64(f*1000 + 0.5)
	}
	if p.WeightGrams <= 0 {
		return p, fieldErr("weight_kg", "required", "Enter the parcel's weight: the products have no weight.")
	}
	return p, nil
}

// Quotes prices a label with each service (couriers with a rates API).
func (s *Service) Quotes(ctx context.Context, orderID uuid.UUID, in LabelInput) ([]Quote, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return nil, err
	}
	g, ok := s.carriers[in.Carrier]
	if !ok {
		return nil, errs.NotFound("courier_not_found", "Courier not found.")
	}
	j, err := s.job(ctx, orderID, in.FulfillmentOrderID)
	if err != nil {
		return nil, err
	}
	p, err := s.parcel(ctx, j, in)
	if err != nil {
		return nil, err
	}
	c, test, err := s.accountCreds(ctx, in.Carrier, true)
	if err != nil {
		return nil, err
	}
	q, err := g.Quote(ctx, c, test, QuoteRequest{From: j.from, To: j.to, Parcel: p, Items: j.items, Value: j.value, Currency: j.order.Currency})
	if errors.Is(err, ErrUnsupported) {
		return []Quote{}, nil
	}
	if err != nil {
		return nil, s.carrierErr(in.Carrier, err)
	}
	return q, nil
}

// BuyLabel books the shipment with the courier and fulfils the items with
// its tracking number; the label is kept for printing. If the fulfilment
// can't be recorded, the booking is cancelled again.
func (s *Service) BuyLabel(ctx context.Context, orderID uuid.UUID, in LabelInput) (ShipmentView, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return ShipmentView{}, err
	}
	g, ok := s.carriers[in.Carrier]
	if !ok {
		return ShipmentView{}, errs.NotFound("courier_not_found", "Courier not found.")
	}
	info := g.Info()
	j, err := s.job(ctx, orderID, in.FulfillmentOrderID)
	if err != nil {
		return ShipmentView{}, err
	}
	// The buyer can't cancel or change the order from here on (specs-v2/60):
	// closed before the courier is called, so the two never race.
	if err := s.orders.CloseCustomerChanges(ctx, orderID); err != nil {
		return ShipmentView{}, err
	}
	if in.Service != "" && !slices.ContainsFunc(s.servicesFor(in.Carrier, j.from.Country, j.to.Country), func(sv Product) bool { return sv.Code == in.Service }) {
		return ShipmentView{}, fieldErr("service", "invalid", "Choose one of "+info.Name+"'s services for this route.")
	}
	p, err := s.parcel(ctx, j, in)
	if err != nil {
		return ShipmentView{}, err
	}
	c, test, err := s.accountCreds(ctx, in.Carrier, true)
	if err != nil {
		return ShipmentView{}, err
	}
	cod := int64(0)
	if in.CollectCOD {
		if !info.COD {
			return ShipmentView{}, fieldErr("collect_cod", "unsupported", info.Name+" doesn't collect cash on delivery.")
		}
		cod = j.cod
	}
	id := ids.New()
	desc := j.items[0].Title
	if len(j.items) > 1 {
		desc = strconv.Itoa(len(j.items)) + " items"
	}
	sh, err := g.Create(ctx, c, test, ShipmentRequest{Reference: j.order.Name, OrderNumber: id.String(), Service: in.Service, From: j.from, To: j.to,
		Parcel: p, Items: j.items, Value: j.value, Shipping: j.ship, COD: cod, Currency: j.order.Currency, Description: desc, ShipDate: time.Now()})
	if err != nil {
		s.log.WarnContext(ctx, "label purchase failed", "carrier", in.Carrier, "order_id", orderID, "error", err)
		return ShipmentView{}, s.carrierErr(in.Carrier, err)
	}
	before := map[uuid.UUID]bool{}
	for _, f := range j.order.Fulfillments {
		before[f.ID] = true
	}
	o, err := s.orders.Fulfil(ctx, orderID, orders.FulfilInput{FulfillmentOrderID: in.FulfillmentOrderID, TrackingCompany: info.Name,
		TrackingNumber: sh.Tracking, TrackingURL: sh.TrackingURL, NotifyCustomer: in.NotifyCustomer})
	if err != nil {
		if cerr := g.Cancel(ctx, c, test, sh); cerr != nil && !errors.Is(cerr, ErrUnsupported) {
			s.log.ErrorContext(ctx, "label bought but the fulfilment failed and the booking couldn't be cancelled", "carrier", in.Carrier,
				"tracking", sh.Tracking, "error", cerr)
		}
		return ShipmentView{}, err
	}
	var fulfillment uuid.UUID
	for _, f := range o.Fulfillments {
		if !before[f.ID] {
			fulfillment = f.ID
		}
	}
	status := "active"
	if sh.Label == nil {
		status = "label_pending"
	}
	var out ShipmentView
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO shipments (store_id, id, order_id, fulfillment_id, carrier, service, external_ref, tracking_number, tracking_url,
			status, label, test, cod_amount, currency, weight_grams, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
			tx.StoreID(), id, orderID, fulfillment, in.Carrier, sh.Service, sh.Ref, sh.Tracking, sh.TrackingURL, status, sh.Label, test, cod, j.order.Currency,
			p.WeightGrams, actorName(ctx)); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "shipping_label.created", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"carrier": in.Carrier, "tracking_number": sh.Tracking, "cod": cod, "test": test}}); err != nil {
			return err
		}
		out, err = loadShipment(ctx, tx, id)
		return err
	})
	return out, err
}

func actorName(ctx context.Context) string {
	a := audit.ActorFrom(ctx)
	return cmpOr(a.Name, a.ID)
}

// ---------- shipments ----------

type ShipmentView struct {
	ID             uuid.UUID `json:"id"`
	OrderID        uuid.UUID `json:"order_id"`
	FulfillmentID  uuid.UUID `json:"fulfillment_id"`
	Carrier        string    `json:"carrier"`
	Service        string    `json:"service"`
	TrackingNumber string    `json:"tracking_number"`
	TrackingURL    string    `json:"tracking_url"`
	Status         string    `json:"status"`
	ShipmentStatus string    `json:"shipment_status"`
	HasLabel       bool      `json:"has_label"`
	Test           bool      `json:"test"`
	COD            string    `json:"cod"`
	Events         []Event   `json:"events"`
	CreatedBy      string    `json:"created_by"`
	CreatedAt      time.Time `json:"created_at"`
}

const shipmentCols = `id, order_id, fulfillment_id, carrier, service, tracking_number, tracking_url, status, shipment_status, label IS NOT NULL, test,
	cod_amount, currency, events, created_by, created_at`

func scanShipment(row interface{ Scan(...any) error }) (ShipmentView, error) {
	var v ShipmentView
	var cod int64
	var cur string
	var events []byte
	err := row.Scan(&v.ID, &v.OrderID, &v.FulfillmentID, &v.Carrier, &v.Service, &v.TrackingNumber, &v.TrackingURL, &v.Status, &v.ShipmentStatus,
		&v.HasLabel, &v.Test, &cod, &cur, &events, &v.CreatedBy, &v.CreatedAt)
	if cod > 0 {
		v.COD = decimalOf(cod, cur)
	}
	v.Events = []Event{}
	_ = json.Unmarshal(events, &v.Events)
	return v, err
}

func loadShipment(ctx context.Context, tx db.TenantTx, id uuid.UUID) (ShipmentView, error) {
	v, err := scanShipment(tx.QueryRow(ctx, `SELECT `+shipmentCols+` FROM shipments WHERE id = $1`, id))
	if noRows(err) {
		return v, ErrShipmentNotFound
	}
	return v, err
}

// Shipments lists an order's labels.
func (s *Service) Shipments(ctx context.Context, orderID uuid.UUID) ([]ShipmentView, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	out := []ShipmentView{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+shipmentCols+` FROM shipments WHERE order_id = $1 ORDER BY created_at`, orderID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			v, err := scanShipment(rows)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return rows.Err()
	})
	return out, err
}

type shipmentRow struct {
	ShipmentView
	Ref   string
	Label []byte
}

func (s *Service) loadRow(ctx context.Context, tx db.TenantTx, id uuid.UUID) (shipmentRow, error) {
	var r shipmentRow
	v, err := loadShipment(ctx, tx, id)
	if err != nil {
		return r, err
	}
	r.ShipmentView = v
	err = tx.QueryRow(ctx, `SELECT external_ref, label FROM shipments WHERE id = $1`, id).Scan(&r.Ref, &r.Label)
	return r, err
}

func (r shipmentRow) shipment() Shipment {
	return Shipment{Ref: r.Ref, Tracking: r.TrackingNumber, TrackingURL: r.TrackingURL, Service: r.Service}
}

// Label returns the label PDF, fetching it from the courier when it was
// still being prepared.
func (s *Service) Label(ctx context.Context, id uuid.UUID) ([]byte, string, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return nil, "", err
	}
	var r shipmentRow
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		r, err = s.loadRow(ctx, tx, id)
		return err
	}); err != nil {
		return nil, "", err
	}
	name := "label-" + strings.NewReplacer("/", "-", " ", "").Replace(r.TrackingNumber) + ".pdf"
	if r.Label != nil {
		return r.Label, name, nil
	}
	g := s.carriers[r.Carrier]
	c, test, err := s.accountCreds(ctx, r.Carrier, false)
	if err != nil {
		return nil, "", err
	}
	pdf, err := g.Label(ctx, c, test || r.Test, r.shipment())
	if err != nil {
		return nil, "", s.carrierErr(r.Carrier, err)
	}
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE shipments SET label = $2, status = CASE WHEN status = 'label_pending' THEN 'active' ELSE status END WHERE id = $1`, id, pdf)
		return err
	})
	return pdf, name, err
}

// CancelLabel cancels the booking with the courier (or voids it here when
// the courier has no cancellation, like DHL's unbilled waybills) and undoes
// the fulfilment, so the items can ship again.
func (s *Service) CancelLabel(ctx context.Context, id uuid.UUID) (ShipmentView, error) {
	if err := authz.Require(ctx, authz.OrdersFulfill); err != nil {
		return ShipmentView{}, err
	}
	var r shipmentRow
	if err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		r, err = s.loadRow(ctx, tx, id)
		return err
	}); err != nil {
		return ShipmentView{}, err
	}
	if r.Status == "cancelled" {
		return r.ShipmentView, nil
	}
	if r.ShipmentStatus != "" && r.ShipmentStatus != "attempted_delivery" {
		return ShipmentView{}, errs.Conflict("shipment_moving", "The courier already has this parcel; it can't be cancelled here.")
	}
	g := s.carriers[r.Carrier]
	c, test, err := s.accountCreds(ctx, r.Carrier, false)
	if err != nil {
		return ShipmentView{}, err
	}
	voided := false
	if err := g.Cancel(ctx, c, test || r.Test, r.shipment()); errors.Is(err, ErrUnsupported) {
		voided = true
	} else if err != nil {
		return ShipmentView{}, s.carrierErr(r.Carrier, err)
	}
	if _, err := s.orders.CancelFulfillment(ctx, r.OrderID, r.FulfillmentID); err != nil && !errors.Is(err, orders.ErrFulfillmentNotFound) {
		return ShipmentView{}, err
	}
	var out ShipmentView
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE shipments SET status = 'cancelled', finished_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "shipping_label.cancelled", ResourceType: "order", ResourceID: r.OrderID.String(),
			Metadata: map[string]any{"carrier": r.Carrier, "tracking_number": r.TrackingNumber, "voided_here_only": voided}}); err != nil {
			return err
		}
		out, err = loadShipment(ctx, tx, id)
		return err
	})
	return out, err
}
