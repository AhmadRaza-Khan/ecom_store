package couriers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// DHL Express (MyDHL API, REST 3.3.4): rates, shipments with a PDF label
// and tracking checkpoints, authenticated with the API key and secret DHL
// issues (HTTP Basic) and the shipper's DHL account number. Unused
// waybills aren't billed, so there's nothing to cancel at DHL.
// Docs: https://developer.dhl.com/api-reference/dhl-express-mydhl-api

const (
	DHLLiveURL = "https://express.api.dhl.com/mydhlapi"
	DHLTestURL = "https://express.api.dhl.com/mydhlapi/test"
)

type DHL struct {
	HTTP             *http.Client
	LiveURL, TestURL string
}

func NewDHL() *DHL {
	return &DHL{HTTP: &http.Client{Timeout: 25 * time.Second}, LiveURL: DHLLiveURL, TestURL: DHLTestURL}
}

func (g *DHL) Info() Info {
	return Info{Carrier: CarrierDHL, Name: "DHL Express", Countries: []string{"*"},
		Fields: []Field{{Key: "api_key", Required: true}, {Key: "api_secret", Secret: true, Required: true}, {Key: "account_number", Required: true}},
		Services: []Product{{Code: "N", Name: "Express Domestic", Domestic: true}, {Code: "P", Name: "Express Worldwide", International: true},
			{Code: "H", Name: "Economy Select", International: true}},
		Rates: true, SignupURL: "https://developer.dhl.com", DocsURL: "https://developer.dhl.com/api-reference/dhl-express-mydhl-api",
		TrackURL: "https://www.dhl.com/en/express/tracking.html?AWB=%s"}
}

var dhlAccount = regexp.MustCompile(`^[0-9]{6,12}$`)

func (g *DHL) Check(c Creds) error {
	if v := c["account_number"]; v != "" && !dhlAccount.MatchString(v) {
		return fieldErr("account_number", "invalid", "The DHL Express account number is 9 digits, like 960123456.")
	}
	return nil
}

func (g *DHL) base(test bool) string {
	if test {
		return g.TestURL
	}
	return g.LiveURL
}

func (g *DHL) headers(c Creds) map[string]string {
	auth := base64.StdEncoding.EncodeToString([]byte(c["api_key"] + ":" + c["api_secret"]))
	return map[string]string{"Authorization": "Basic " + auth, "Message-Reference": uuid.NewString(), "x-version": "3.3.4",
		"Webstore-Platform-Name": "Sooquna"}
}

func (g *DHL) api() httpJSON {
	return httpJSON{carrier: CarrierDHL, client: g.HTTP, message: func(raw []byte) string {
		var e struct {
			Title             string   `json:"title"`
			Detail            string   `json:"detail"`
			AdditionalDetails []string `json:"additionalDetails"`
		}
		if json.Unmarshal(raw, &e) != nil {
			return ""
		}
		msg := cmpOr(e.Detail, e.Title)
		if len(e.AdditionalDetails) > 0 {
			msg += " " + strings.Join(e.AdditionalDetails, " ")
		}
		return strings.TrimSpace(msg)
	}}
}

// TestConnection validates an address: a good key gets an answer, a bad one 401.
func (g *DHL) TestConnection(ctx context.Context, c Creds, test bool) error {
	q := url.Values{"type": {"delivery"}, "countryCode": {"QA"}, "cityName": {"Doha"}}
	err := g.api().do(ctx, http.MethodGet, g.base(test)+"/address-validate?"+q.Encode(), g.headers(c), nil, nil)
	if probeErr(err) != nil {
		var ce *CarrierError
		if errors.As(err, &ce) {
			ce.Message = "DHL rejected the API key or secret."
		}
		return err
	}
	return nil
}

func kgOf(grams int64) float64 {
	if grams < 100 {
		grams = 100 // DHL rates a parcel at 0.1 kg at least
	}
	return float64(grams) / 1000
}

func dim(v float64) float64 { return max(1, v) }

func (g *DHL) Quote(ctx context.Context, c Creds, test bool, q QuoteRequest) ([]Quote, error) {
	p := q.Parcel
	v := url.Values{"accountNumber": {c["account_number"]}, "originCountryCode": {q.From.Country}, "originCityName": {orDash(q.From.City)},
		"originPostalCode": {q.From.Zip}, "destinationCountryCode": {q.To.Country}, "destinationCityName": {orDash(q.To.City)},
		"destinationPostalCode": {q.To.Zip}, "weight": {strconv.FormatFloat(kgOf(p.WeightGrams), 'f', 3, 64)},
		"length": {strconv.FormatFloat(dim(p.LengthCm), 'f', 1, 64)}, "width": {strconv.FormatFloat(dim(p.WidthCm), 'f', 1, 64)},
		"height": {strconv.FormatFloat(dim(p.HeightCm), 'f', 1, 64)}, "plannedShippingDate": {time.Now().Add(24 * time.Hour).Format("2006-01-02")},
		"isCustomsDeclarable": {strconv.FormatBool(q.From.Country != q.To.Country)}, "unitOfMeasurement": {"metric"}}
	var res struct {
		Products []struct {
			ProductName string `json:"productName"`
			ProductCode string `json:"productCode"`
			TotalPrice  []struct {
				CurrencyType  string  `json:"currencyType"`
				PriceCurrency string  `json:"priceCurrency"`
				Price         float64 `json:"price"`
			} `json:"totalPrice"`
			DeliveryCapabilities struct {
				TotalTransitDays json.Number `json:"totalTransitDays"`
			} `json:"deliveryCapabilities"`
		} `json:"products"`
	}
	if err := g.api().do(ctx, http.MethodGet, g.base(test)+"/rates?"+v.Encode(), g.headers(c), nil, &res); err != nil {
		return nil, err
	}
	var out []Quote
	for _, pr := range res.Products {
		for _, tp := range pr.TotalPrice {
			if tp.Price <= 0 || tp.PriceCurrency == "" || (tp.CurrencyType != "BILLC" && len(pr.TotalPrice) > 1) {
				continue
			}
			days, _ := pr.DeliveryCapabilities.TotalTransitDays.Int64()
			out = append(out, Quote{Service: pr.ProductCode, Name: "DHL " + titleCase(pr.ProductName), Amount: minor(tp.Price, tp.PriceCurrency),
				Currency: tp.PriceCurrency, Days: int(days)})
			break
		}
	}
	return out, nil
}

func titleCase(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func dhlParty(p Party) map[string]any {
	contact := map[string]string{"phone": orDash(p.Phone), "companyName": cmpOr(p.Company, cmpOr(p.Name, "-")), "fullName": cmpOr(p.Name, "-")}
	if p.Email != "" {
		contact["email"] = p.Email
	}
	addr := map[string]string{"postalCode": p.Zip, "cityName": orDash(p.City), "countryCode": p.Country, "addressLine1": orDash(p.Address1)}
	if p.Address2 != "" {
		addr["addressLine2"] = p.Address2
	}
	return map[string]any{"postalAddress": addr, "contactInformation": contact}
}

func (g *DHL) Create(ctx context.Context, c Creds, test bool, r ShipmentRequest) (Shipment, error) {
	if r.COD > 0 {
		return Shipment{}, &CarrierError{Carrier: CarrierDHL, Code: "no_cod", Message: "DHL Express doesn't collect cash on delivery."}
	}
	product := r.Service
	if product == "" {
		product = "P"
		if r.From.Country == r.To.Country {
			product = "N"
		}
	}
	customs := r.From.Country != r.To.Country
	at := r.ShipDate
	if at.IsZero() {
		at = time.Now().Add(2 * time.Hour)
	}
	_, offset := at.Zone()
	planned := at.Format("2006-01-02T15:04:05") + fmt.Sprintf("GMT%+03d:%02d", offset/3600, (abs(offset)%3600)/60)
	p := r.Parcel
	content := map[string]any{
		"packages": []map[string]any{{"weight": kgOf(p.WeightGrams), "dimensions": map[string]float64{"length": dim(p.LengthCm), "width": dim(p.WidthCm),
			"height": dim(p.HeightCm)}}},
		"isCustomsDeclarable": customs, "description": cmpOr(r.Description, "Merchandise"), "incoterm": "DAP", "unitOfMeasurement": "metric",
	}
	if customs {
		content["declaredValue"], content["declaredValueCurrency"] = amount(r.Value, r.Currency), r.Currency
		lines := make([]map[string]any, 0, len(r.Items))
		for i, it := range r.Items {
			w := kgOf(it.WeightGrams * max(it.Quantity, 1))
			lines = append(lines, map[string]any{"number": i + 1, "description": it.Title, "price": amount(it.UnitPrice, r.Currency),
				"quantity": map[string]any{"value": it.Quantity, "unitOfMeasurement": "PCS"}, "manufacturerCountry": r.From.Country,
				"weight": map[string]float64{"netValue": w, "grossValue": w}})
		}
		content["exportDeclaration"] = map[string]any{"lineItems": lines,
			"invoice": map[string]string{"number": strings.TrimPrefix(r.Reference, "#"), "date": at.Format("2006-01-02")}}
	}
	body := map[string]any{
		"plannedShippingDateAndTime": planned, "pickup": map[string]bool{"isRequested": false}, "productCode": product,
		"accounts":              []map[string]string{{"typeCode": "shipper", "number": c["account_number"]}},
		"customerReferences":    []map[string]string{{"value": r.Reference, "typeCode": "CU"}},
		"outputImageProperties": map[string]any{"encodingFormat": "pdf", "imageOptions": []map[string]any{{"typeCode": "label", "templateName": "ECOM26_84_001"}}},
		"customerDetails":       map[string]any{"shipperDetails": dhlParty(r.From), "receiverDetails": dhlParty(r.To)},
		"content":               content,
	}
	var res struct {
		ShipmentTrackingNumber string `json:"shipmentTrackingNumber"`
		Documents              []struct {
			TypeCode string `json:"typeCode"`
			Content  string `json:"content"`
		} `json:"documents"`
	}
	if err := g.api().do(ctx, http.MethodPost, g.base(test)+"/shipments", g.headers(c), body, &res); err != nil {
		return Shipment{}, err
	}
	if res.ShipmentTrackingNumber == "" {
		return Shipment{}, &CarrierError{Carrier: CarrierDHL, Code: "no_shipment", Message: "DHL didn't return a waybill number."}
	}
	out := Shipment{Ref: res.ShipmentTrackingNumber, Tracking: res.ShipmentTrackingNumber, Service: product,
		TrackingURL: fmt.Sprintf(g.Info().TrackURL, url.QueryEscape(res.ShipmentTrackingNumber))}
	for _, d := range res.Documents {
		if d.TypeCode == "label" {
			out.Label, _ = base64.StdEncoding.DecodeString(d.Content)
		}
	}
	return out, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Label: DHL returns the label with the shipment.
func (g *DHL) Label(context.Context, Creds, bool, Shipment) ([]byte, error) {
	return nil, ErrUnsupported
}

// Cancel: an unused DHL waybill isn't billed; voiding it here is enough.
func (g *DHL) Cancel(context.Context, Creds, bool, Shipment) error { return ErrUnsupported }

var dhlWaybill = regexp.MustCompile(`^[0-9A-Za-z]{6,40}$`)

// dhlStatus maps DHL checkpoint codes to the fulfillment's status.
func dhlStatus(code string) Status {
	switch strings.ToUpper(code) {
	case "OK", "DD":
		return StatusDelivered
	case "WC":
		return StatusOut
	case "NH", "BA", "CA", "RD", "MD", "TD":
		return StatusAttempted
	case "RT":
		return StatusReturned
	case "SA", "":
		return StatusNone
	}
	return StatusInTransit // PU, PL, DF, AF, AR, CC, CR, IC…
}

func (g *DHL) Track(ctx context.Context, c Creds, test bool, s Shipment) (Tracking, error) {
	if !dhlWaybill.MatchString(s.Tracking) {
		return Tracking{}, &CarrierError{Carrier: CarrierDHL, Code: "bad_reference", Message: "Not a DHL waybill number."}
	}
	var res struct {
		Shipments []struct {
			Events []struct {
				Date        string `json:"date"`
				Time        string `json:"time"`
				GMTOffset   string `json:"GMTOffset"`
				TypeCode    string `json:"typeCode"`
				Description string `json:"description"`
				ServiceArea []struct {
					Description string `json:"description"`
				} `json:"serviceArea"`
			} `json:"events"`
		} `json:"shipments"`
	}
	path := "/shipments/" + url.PathEscape(s.Tracking) + "/tracking?trackingView=all-checkpoints&levelOfDetail=shipment"
	if err := g.api().do(ctx, http.MethodGet, g.base(test)+path, g.headers(c), nil, &res); err != nil {
		return Tracking{}, err
	}
	if len(res.Shipments) == 0 {
		return Tracking{}, nil
	}
	var events []Event
	for _, e := range res.Shipments[0].Events {
		at, err := time.Parse("2006-01-02T15:04:05-07:00", e.Date+"T"+e.Time+cmpOr(e.GMTOffset, "+00:00"))
		if err != nil {
			at, _ = time.Parse("2006-01-02T15:04:05", e.Date+"T"+e.Time)
		}
		ev := Event{At: at.UTC(), Code: e.TypeCode, Description: e.Description}
		if len(e.ServiceArea) > 0 {
			ev.Location = e.ServiceArea[0].Description
		}
		events = append(events, ev)
	}
	return tracked(events, func(e Event) Status { return dhlStatus(e.Code) }), nil
}
