package couriers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// NBOX (Qatar): last-mile delivery and 3PL. The seller API books orders
// (prepaid or cash on delivery), returns the AWB label as a PDF and pushes
// tracking through webhooks; it has no tracking lookup. Sellers sign in with
// their NBOX email, password and shop domain to get a shop token.
// Docs: https://nbox.now/docs/api (OpenAPI: /api/seller/openapi-spec.json)

const (
	NBoxLiveURL    = "https://nbox.now"
	NBoxStagingURL = "https://staging.nbox.now"
)

type NBox struct {
	HTTP                *http.Client
	LiveURL, StagingURL string

	mu     sync.Mutex
	tokens map[string]string
}

func NewNBox() *NBox {
	return &NBox{HTTP: &http.Client{Timeout: 20 * time.Second}, LiveURL: NBoxLiveURL, StagingURL: NBoxStagingURL, tokens: map[string]string{}}
}

func (g *NBox) Info() Info {
	return Info{Carrier: CarrierNBox, Name: "NBOX", Countries: []string{"QA"},
		Fields:   []Field{{Key: "email", Required: true}, {Key: "password", Secret: true, Required: true}, {Key: "shop_domain", Required: true}},
		Services: []Product{{Code: "auto", Name: "Best available (NBOX chooses)", Domestic: true, International: true}},
		Rates:    true, COD: true, Cancel: true, Webhook: true,
		SignupURL: "https://nbox.qa", DocsURL: "https://nbox.now/docs/api", TrackURL: ""}
}

func (g *NBox) Check(Creds) error { return nil }

func (g *NBox) base(test bool) string {
	if test {
		return g.StagingURL
	}
	return g.LiveURL
}

func (g *NBox) api() httpJSON {
	return httpJSON{carrier: CarrierNBox, client: g.HTTP, message: func(raw []byte) string {
		var e struct {
			Message string `json:"message"`
			Errors  []struct {
				Field, Message string
			} `json:"errors"`
		}
		if json.Unmarshal(raw, &e) == nil {
			if len(e.Errors) > 0 && e.Errors[0].Message != "" {
				return strings.TrimSpace(e.Errors[0].Field + " " + e.Errors[0].Message)
			}
			return e.Message
		}
		return ""
	}}
}

// token signs in (once per credentials) for a shop token.
func (g *NBox) token(ctx context.Context, c Creds, test bool, fresh bool) (string, error) {
	key := fmt.Sprintf("%t|%s|%s|%x", test, c["email"], c["shop_domain"], sha256.Sum256([]byte(c["password"])))
	g.mu.Lock()
	tok, ok := g.tokens[key]
	g.mu.Unlock()
	if ok && !fresh {
		return tok, nil
	}
	var res struct {
		Status  string `json:"status"`
		Token   string `json:"token"`
		Message string `json:"message"`
	}
	err := g.api().do(ctx, http.MethodPost, g.base(test)+"/api/login", nil, map[string]any{
		"email": c["email"], "password": c["password"], "shopId": c["shop_domain"], "shopName": c["shop_name"], "platform": "sooquna",
		"url": "https://" + c["shop_domain"]}, &res)
	if err != nil {
		var ce *CarrierError
		if errors.As(err, &ce) && ce.Code == "unauthorized" {
			ce.Message = "NBOX rejected the email, password or shop domain."
		}
		return "", err
	}
	if res.Token == "" {
		return "", &CarrierError{Carrier: CarrierNBox, Code: "unauthorized", Message: cmpOr(res.Message, "NBOX didn't sign in.")}
	}
	g.mu.Lock()
	g.tokens[key] = res.Token
	g.mu.Unlock()
	return res.Token, nil
}

// call signs in if needed and retries once with a fresh token on 401.
func (g *NBox) call(ctx context.Context, c Creds, test bool, method, path string, body, into any) ([]byte, error) {
	for attempt := range 2 {
		tok, err := g.token(ctx, c, test, attempt > 0)
		if err != nil {
			return nil, err
		}
		raw, err := g.api().raw(ctx, method, g.base(test)+path, map[string]string{"x-nbox-token": tok, "x-nbox-shop-domain": c["shop_domain"]}, body, into)
		var ce *CarrierError
		if attempt == 0 && errors.As(err, &ce) && ce.Code == "unauthorized" {
			continue
		}
		return raw, err
	}
	return nil, nil
}

func (g *NBox) TestConnection(ctx context.Context, c Creds, test bool) error {
	_, err := g.token(ctx, c, test, true)
	return err
}

func nboxAddress(p Party) map[string]any {
	a := map[string]any{"address": strings.TrimSpace(p.Address1 + " " + p.Address2), "city": p.City, "state": p.Province, "country": p.Country,
		"countryCode": p.Country, "zip": p.Zip}
	if p.Lat != nil && p.Lng != nil {
		a["lat"], a["lng"] = *p.Lat, *p.Lng
	}
	return a
}

func nboxProducts(items []Item, currency string, parcel Parcel) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{"name": it.Title, "price": amount(it.UnitPrice, currency), "quantity": it.Quantity, "currency": currency,
			"grams": it.WeightGrams})
	}
	if len(out) == 0 {
		out = append(out, map[string]any{"name": "Parcel", "quantity": 1, "currency": currency, "grams": parcel.WeightGrams,
			"length": parcel.LengthCm, "width": parcel.WidthCm, "height": parcel.HeightCm})
	}
	return out
}

func (g *NBox) Quote(ctx context.Context, c Creds, test bool, q QuoteRequest) ([]Quote, error) {
	var res struct {
		Rates []struct {
			ServiceCode string  `json:"service_code"`
			ServiceName string  `json:"service_name"`
			ActualRate  float64 `json:"actualRate"`
			DisplayRate float64 `json:"displayRate"`
		} `json:"rates"`
	}
	if _, err := g.call(ctx, c, test, http.MethodPost, "/api/rates", map[string]any{"origin": nboxAddress(q.From), "destination": nboxAddress(q.To),
		"products": nboxProducts(q.Items, q.Currency, q.Parcel)}, &res); err != nil {
		return nil, err
	}
	out := make([]Quote, 0, len(res.Rates))
	for _, r := range res.Rates {
		price := r.DisplayRate // what NBOX shows customers (the merchant's own rules)
		if price == 0 {
			price = r.ActualRate
		}
		out = append(out, Quote{Service: r.ServiceCode, Name: cmpOr(r.ServiceName, r.ServiceCode), Amount: minor(price, cmpOr(q.Currency, "QAR")),
			Currency: cmpOr(q.Currency, "QAR")})
	}
	return out, nil
}

func (g *NBox) Create(ctx context.Context, c Creds, test bool, r ShipmentRequest) (Shipment, error) {
	pay := "prepaid"
	if r.COD > 0 {
		pay = "postpaid"
	}
	service := r.Service
	if service == "" {
		service = "auto"
	}
	first, last, _ := strings.Cut(r.To.Name, " ")
	body := map[string]any{
		"order": map[string]any{"orderNumber": r.OrderNumber, "orderReference": strings.TrimPrefix(r.Reference, "#"), "total": amount(r.Value+r.Shipping, r.Currency),
			"subTotal": amount(r.Value, r.Currency), "currency": r.Currency, "carrier": service, "paymentStatus": pay, "shippingFee": amount(r.Shipping, r.Currency),
			"collectionAmount": amount(r.COD, r.Currency)},
		"customer":    map[string]string{"firstName": first, "lastName": last, "email": r.To.Email, "phone": r.To.Phone},
		"destination": nboxAddress(r.To), "origin": nboxAddress(r.From), "products": nboxProducts(r.Items, r.Currency, r.Parcel),
	}
	var res struct {
		OrderNumber string `json:"orderNumber"`
		ShipmentID  string `json:"shipment_id"`
		AWB         string `json:"awb"`
		TrackingURL string `json:"tracking_url"`
		Carrier     string `json:"carrier"`
	}
	if _, err := g.call(ctx, c, test, http.MethodPost, "/api/order", body, &res); err != nil {
		return Shipment{}, err
	}
	if res.ShipmentID == "" {
		return Shipment{}, &CarrierError{Carrier: CarrierNBox, Code: "no_shipment", Message: "NBOX didn't return a shipment."}
	}
	return Shipment{Ref: cmpOr(res.OrderNumber, r.OrderNumber), Tracking: cmpOr(res.AWB, res.ShipmentID), TrackingURL: res.TrackingURL,
		Service: cmpOr(res.Carrier, service)}, nil
}

// Label: NBOX processes orders asynchronously, so the AWB may take a moment.
func (g *NBox) Label(ctx context.Context, c Creds, test bool, s Shipment) ([]byte, error) {
	id := s.Tracking
	if strings.ContainsAny(id, "/?#") || id == "" {
		return nil, &CarrierError{Carrier: CarrierNBox, Code: "bad_reference", Message: "Not an NBOX shipment."}
	}
	raw, err := g.call(ctx, c, test, http.MethodGet, "/api/awb/"+url.PathEscape(id), nil, nil)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(string(raw), "%PDF") {
		return nil, &CarrierError{Carrier: CarrierNBox, Code: "label_pending", Message: "NBOX is still preparing the label."}
	}
	return raw, nil
}

func (g *NBox) Cancel(ctx context.Context, c Creds, test bool, s Shipment) error {
	var res struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if _, err := g.call(ctx, c, test, http.MethodPost, "/api/order/cancelled", map[string]string{"orderNumber": s.Ref}, &res); err != nil {
		return err
	}
	if res.Status == "failed" {
		return &CarrierError{Carrier: CarrierNBox, Code: "cancel_failed", Message: cmpOr(res.Message, "NBOX couldn't cancel this shipment.")}
	}
	return nil
}

// Track: NBOX only pushes tracking (webhooks).
func (g *NBox) Track(context.Context, Creds, bool, Shipment) (Tracking, error) {
	return Tracking{}, ErrUnsupported
}

// Register subscribes our webhook to every shipment update.
func (g *NBox) Register(ctx context.Context, c Creds, test bool, hook string) (string, error) {
	var res struct {
		Webhook struct {
			ID string `json:"id"`
		} `json:"webhook"`
	}
	if _, err := g.call(ctx, c, test, http.MethodPost, "/api/webhooks", map[string]any{"url": hook, "events": []string{"shipment.update"},
		"description": "Sooquna tracking"}, &res); err != nil {
		return "", err
	}
	return res.Webhook.ID, nil
}

// nboxStatus maps NBOX's status events to the fulfillment's.
func nboxStatus(ev string) Status {
	ev = strings.TrimPrefix(strings.ToLower(ev), "shipment.")
	switch ev {
	case "picked_up", "in_transit_pickup", "in_transit":
		return StatusInTransit
	case "out_for_delivery":
		return StatusOut
	case "completed", "delivered":
		return StatusDelivered
	case "failed", "not_collected":
		return StatusAttempted
	case "returned":
		return StatusReturned
	case "cancelled":
		return StatusCancelled
	}
	return StatusNone // new, fulfilled, pickup, pickup_failed, on_hold: not the buyer's concern
}

// Webhook reads a shipment update: the event (data.status_event) and the
// order it's for.
func (g *NBox) Webhook(_ Creds, _ http.Header, body []byte) (string, Tracking, error) {
	var ev struct {
		Event string         `json:"event"`
		Data  map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || ev.Data == nil {
		return "", Tracking{}, errors.New("not an NBOX webhook")
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := ev.Data[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	ref := str("orderNumber", "order_number", "shipment_id", "awb", "reference")
	status := str("status_event", "status")
	if ref == "" {
		return "", Tracking{}, errors.New("not an NBOX shipment update")
	}
	t := Tracking{Status: nboxStatus(cmpOr(status, ev.Event))}
	desc := strings.ReplaceAll(strings.TrimPrefix(cmpOr(status, ev.Event), "shipment."), "_", " ")
	t.Events = []Event{{At: time.Now().UTC(), Code: status, Description: desc, Location: str("location", "city")}}
	return ref, t, nil
}

// amount is minor units as the decimal number couriers expect.
func amount(minorUnits int64, currency string) float64 {
	return float64(minorUnits) / math.Pow10(exponent(currency))
}

// minor converts a courier's decimal price to minor units.
func minor(v float64, currency string) int64 {
	return int64(math.Round(v * math.Pow10(exponent(currency))))
}
