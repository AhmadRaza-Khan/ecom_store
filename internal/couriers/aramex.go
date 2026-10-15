package couriers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Aramex (Gulf and international): the Shipping Services API's JSON
// endpoints — CreateShipments (label as a PDF link), CalculateRate,
// TrackShipments. Every call carries the account's ClientInfo (API user,
// password, account number, PIN, entity and country). Aramex has no API to
// cancel a booked shipment: that is done with Aramex. COD is the "CODS"
// service with the amount to collect.
// Docs: Aramex Shipping Services API manual (aramex.com/developers).

const (
	AramexLiveURL    = "https://ws.aramex.net/shippingapi.v2"
	AramexSandboxURL = "https://ws.sbx.aramex.net/shippingapi.v2"
)

type Aramex struct {
	HTTP                *http.Client
	LiveURL, SandboxURL string
}

func NewAramex() *Aramex {
	return &Aramex{HTTP: &http.Client{Timeout: 25 * time.Second}, LiveURL: AramexLiveURL, SandboxURL: AramexSandboxURL}
}

func (g *Aramex) Info() Info {
	return Info{Carrier: CarrierAramex, Name: "Aramex", Countries: []string{"*"},
		Fields: []Field{{Key: "username", Required: true}, {Key: "password", Secret: true, Required: true}, {Key: "account_number", Required: true},
			{Key: "account_pin", Secret: true, Required: true}, {Key: "account_entity", Required: true}, {Key: "account_country_code", Required: true}},
		Services: []Product{{Code: "DOM:OND", Name: "Domestic (overnight)", Domestic: true},
			{Code: "EXP:PPX", Name: "Priority Parcel Express", International: true},
			{Code: "EXP:DPX", Name: "Deferred Parcel Express", International: true},
			{Code: "EXP:GPX", Name: "Ground Parcel Express", International: true}},
		Rates: true, COD: true, SignupURL: "https://www.aramex.com", DocsURL: "https://www.aramex.com/developers",
		TrackURL: "https://www.aramex.com/track/results?ShipmentNumber=%s"}
}

var (
	aramexEntity  = regexp.MustCompile(`^[A-Za-z]{3}$`)
	aramexCountry = regexp.MustCompile(`^[A-Za-z]{2}$`)
)

func (g *Aramex) Check(c Creds) error {
	switch {
	case c["account_entity"] != "" && !aramexEntity.MatchString(c["account_entity"]):
		return fieldErr("account_entity", "invalid", "The account entity is a 3-letter code, like DOH for Doha.")
	case c["account_country_code"] != "" && !aramexCountry.MatchString(c["account_country_code"]):
		return fieldErr("account_country_code", "invalid", "The account country is a 2-letter code, like QA.")
	}
	return nil
}

func (g *Aramex) base(test bool) string {
	if test {
		return g.SandboxURL
	}
	return g.LiveURL
}

func (g *Aramex) clientInfo(c Creds) map[string]any {
	return map[string]any{"UserName": c["username"], "Password": c["password"], "Version": "v1.0", "AccountNumber": c["account_number"],
		"AccountPin": c["account_pin"], "AccountEntity": strings.ToUpper(c["account_entity"]),
		"AccountCountryCode": strings.ToUpper(c["account_country_code"]), "Source": 24}
}

type aramexNotification struct {
	Code    string `json:"Code"`
	Message string `json:"Message"`
}

// notifyErr turns Aramex's notifications into an error; ClientInfo problems
// are bad credentials.
func notifyErr(list []aramexNotification) error {
	if len(list) == 0 {
		return &CarrierError{Carrier: CarrierAramex, Code: "error", Message: "Aramex returned an error."}
	}
	msgs := make([]string, 0, len(list))
	code := "error"
	for _, n := range list {
		msgs = append(msgs, strings.TrimSpace(n.Code+" "+n.Message))
		m := strings.ToLower(n.Message)
		if n.Code == "ERR82" || strings.Contains(m, "clientinfo") || strings.Contains(m, "invalid username") || strings.Contains(m, "password") {
			code = "unauthorized"
		}
	}
	return &CarrierError{Carrier: CarrierAramex, Code: code, Message: strings.Join(msgs, "; ")}
}

func (g *Aramex) call(ctx context.Context, test bool, path string, body, into any) error {
	return httpJSON{carrier: CarrierAramex, client: g.HTTP}.do(ctx, http.MethodPost, g.base(test)+path, nil, body, into)
}

// jsonDate is WCF's JSON date, "/Date(1718000000000)/".
func jsonDate(t time.Time) string { return fmt.Sprintf("/Date(%d)/", t.UnixMilli()) }

var wcfDate = regexp.MustCompile(`/Date\((-?\d+)([+-]\d{4})?\)/`)

func parseJSONDate(s string) time.Time {
	m := wcfDate.FindStringSubmatch(s)
	if m == nil {
		t, _ := time.Parse(time.RFC3339, s)
		return t
	}
	ms, _ := strconv.ParseInt(m[1], 10, 64)
	return time.UnixMilli(ms).UTC()
}

func aramexParty(p Party, account string) map[string]any {
	return map[string]any{
		"AccountNumber": account,
		"PartyAddress": map[string]any{"Line1": orDash(p.Address1), "Line2": p.Address2, "Line3": "", "City": orDash(p.City),
			"StateOrProvinceCode": p.Province, "PostCode": p.Zip, "CountryCode": p.Country},
		"Contact": map[string]any{"PersonName": cmpOr(p.Name, "-"), "CompanyName": cmpOr(p.Company, cmpOr(p.Name, "-")), "PhoneNumber1": orDash(p.Phone),
			"PhoneNumber2": "", "CellPhone": orDash(p.Phone), "EmailAddress": p.Email, "Type": ""},
	}
}

func aramexAddress(p Party) map[string]any {
	return map[string]any{"Line1": orDash(p.Address1), "Line2": p.Address2, "Line3": "", "City": orDash(p.City), "StateOrProvinceCode": p.Province,
		"PostCode": p.Zip, "CountryCode": p.Country}
}

// serviceFor picks the product: the merchant's choice, else domestic or
// Priority Parcel Express.
func aramexService(code string, domestic bool) (group, typ string) {
	if g, t, ok := strings.Cut(code, ":"); ok {
		return g, t
	}
	if domestic {
		return "DOM", "OND"
	}
	return "EXP", "PPX"
}

func aramexDetails(p Parcel, group, typ, desc, origin string, pieces int) map[string]any {
	return map[string]any{
		"Dimensions":   map[string]any{"Length": dim(p.LengthCm), "Width": dim(p.WidthCm), "Height": dim(p.HeightCm), "Unit": "CM"},
		"ActualWeight": map[string]any{"Unit": "KG", "Value": kgOf(p.WeightGrams)}, "ChargeableWeight": nil,
		"DescriptionOfGoods": cmpOr(desc, "Merchandise"), "GoodsOriginCountry": origin, "NumberOfPieces": max(pieces, 1),
		"ProductGroup": group, "ProductType": typ, "PaymentType": "P", "PaymentOptions": "", "Services": "", "Items": []any{},
	}
}

func (g *Aramex) rate(ctx context.Context, c Creds, test bool, q QuoteRequest, code string) (Quote, error) {
	domestic := q.From.Country == q.To.Country
	group, typ := aramexService(code, domestic)
	var res struct {
		HasErrors     bool                 `json:"HasErrors"`
		Notifications []aramexNotification `json:"Notifications"`
		TotalAmount   struct {
			CurrencyCode string  `json:"CurrencyCode"`
			Value        float64 `json:"Value"`
		} `json:"TotalAmount"`
	}
	body := map[string]any{"ClientInfo": g.clientInfo(c), "Transaction": map[string]string{"Reference1": "rate"},
		"OriginAddress": aramexAddress(q.From), "DestinationAddress": aramexAddress(q.To),
		"ShipmentDetails": aramexDetails(q.Parcel, group, typ, "", q.From.Country, 1), "PreferredCurrencyCode": q.Currency}
	if err := g.call(ctx, test, "/ratecalculator/service_1_0.svc/json/CalculateRate", body, &res); err != nil {
		return Quote{}, err
	}
	if res.HasErrors {
		return Quote{}, notifyErr(res.Notifications)
	}
	name := code
	for _, s := range g.Info().Services {
		if s.Code == group+":"+typ {
			name = "Aramex " + s.Name
		}
	}
	return Quote{Service: group + ":" + typ, Name: name, Amount: minor(res.TotalAmount.Value, res.TotalAmount.CurrencyCode), Currency: res.TotalAmount.CurrencyCode}, nil
}

// Quote prices the default product for the route (domestic or Priority
// Parcel Express).
func (g *Aramex) Quote(ctx context.Context, c Creds, test bool, q QuoteRequest) ([]Quote, error) {
	r, err := g.rate(ctx, c, test, q, q.Service)
	if err != nil {
		return nil, err
	}
	return []Quote{r}, nil
}

// TestConnection prices a small domestic parcel: wrong ClientInfo fails
// with ERR82 or a ClientInfo message.
func (g *Aramex) TestConnection(ctx context.Context, c Creds, test bool) error {
	cc := strings.ToUpper(c["account_country_code"])
	city := map[string]string{"QA": "Doha", "AE": "Dubai", "SA": "Riyadh", "KW": "Kuwait City", "BH": "Manama", "OM": "Muscat", "JO": "Amman", "EG": "Cairo"}[cc]
	p := Party{City: cmpOr(city, "-"), Country: cc}
	_, err := g.rate(ctx, c, test, QuoteRequest{From: p, To: p, Parcel: Parcel{LengthCm: 10, WidthCm: 10, HeightCm: 10, WeightGrams: 500},
		Currency: map[string]string{"QA": "QAR", "AE": "AED", "SA": "SAR"}[cc]}, "")
	if probeErr(err) != nil {
		return err
	}
	return nil
}

func (g *Aramex) Create(ctx context.Context, c Creds, test bool, r ShipmentRequest) (Shipment, error) {
	domestic := r.From.Country == r.To.Country
	group, typ := aramexService(r.Service, domestic)
	at := r.ShipDate
	if at.IsZero() {
		at = time.Now().Add(time.Hour)
	}
	var pieces int64
	for _, it := range r.Items {
		pieces += it.Quantity
	}
	details := aramexDetails(r.Parcel, group, typ, r.Description, r.From.Country, 1)
	if group == "EXP" {
		details["CustomsValueAmount"] = map[string]any{"CurrencyCode": r.Currency, "Value": amount(r.Value, r.Currency)}
	}
	if r.COD > 0 {
		details["Services"] = "CODS"
		details["CashOnDeliveryAmount"] = map[string]any{"CurrencyCode": r.Currency, "Value": amount(r.COD, r.Currency)}
	}
	shipment := map[string]any{
		"Reference1": r.Reference, "Reference2": r.OrderNumber, "Shipper": aramexParty(r.From, c["account_number"]), "Consignee": aramexParty(r.To, ""),
		"ShippingDateTime": jsonDate(at), "DueDate": jsonDate(at.Add(72 * time.Hour)), "Comments": "", "PickupLocation": "Reception",
		"Details": details, "Attachments": []any{},
		"TransportType ": 0, //nolint:gocritic // Aramex's field name ends with a space ("TransportType_x0020_" in its WSDL)
	}
	body := map[string]any{"ClientInfo": g.clientInfo(c), "Transaction": map[string]string{"Reference1": r.OrderNumber},
		"Shipments": []any{shipment}, "LabelInfo": map[string]any{"ReportID": 9201, "ReportType": "URL"}}
	var res struct {
		HasErrors     bool                 `json:"HasErrors"`
		Notifications []aramexNotification `json:"Notifications"`
		Shipments     []struct {
			ID            string               `json:"ID"`
			HasErrors     bool                 `json:"HasErrors"`
			Notifications []aramexNotification `json:"Notifications"`
			ShipmentLabel struct {
				LabelURL string `json:"LabelURL"`
			} `json:"ShipmentLabel"`
		} `json:"Shipments"`
	}
	if err := g.call(ctx, test, "/shipping/service_1_0.svc/json/CreateShipments", body, &res); err != nil {
		return Shipment{}, err
	}
	if len(res.Shipments) == 0 || res.Shipments[0].HasErrors || res.Shipments[0].ID == "" {
		n := res.Notifications
		if len(res.Shipments) > 0 {
			n = append(n, res.Shipments[0].Notifications...)
		}
		return Shipment{}, notifyErr(n)
	}
	s := res.Shipments[0]
	out := Shipment{Ref: s.ID, Tracking: s.ID, Service: group + ":" + typ, TrackingURL: fmt.Sprintf(g.Info().TrackURL, s.ID)}
	if s.ShipmentLabel.LabelURL != "" {
		out.Label, _ = g.download(ctx, s.ShipmentLabel.LabelURL) // kept for Label() otherwise
	}
	return out, nil
}

// download fetches the label PDF from Aramex's link.
func (g *Aramex) download(ctx context.Context, link string) ([]byte, error) {
	if !strings.HasPrefix(link, "https://") && !strings.HasPrefix(link, "http://") {
		return nil, errors.New("not a label link")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil) //nolint:gosec // the label link Aramex returned for this shipment
	if err != nil {
		return nil, err
	}
	resp, err := g.HTTP.Do(req) //nolint:gosec // as above
	if err != nil {
		return nil, &netError{CarrierAramex, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 || !strings.HasPrefix(string(raw), "%PDF") {
		return nil, &CarrierError{Carrier: CarrierAramex, Code: "label_pending", Message: "Aramex hasn't prepared the label yet."}
	}
	return raw, nil
}

// Label prints the label again (PrintLabel).
func (g *Aramex) Label(ctx context.Context, c Creds, test bool, s Shipment) ([]byte, error) {
	group, _ := aramexService(s.Service, false)
	var res struct {
		HasErrors     bool                 `json:"HasErrors"`
		Notifications []aramexNotification `json:"Notifications"`
		ShipmentLabel struct {
			LabelURL string `json:"LabelURL"`
		} `json:"ShipmentLabel"`
	}
	body := map[string]any{"ClientInfo": g.clientInfo(c), "Transaction": map[string]string{"Reference1": s.Ref}, "ShipmentNumber": s.Ref,
		"ProductGroup": group, "OriginEntity": strings.ToUpper(c["account_entity"]), "LabelInfo": map[string]any{"ReportID": 9201, "ReportType": "URL"}}
	if err := g.call(ctx, test, "/shipping/service_1_0.svc/json/PrintLabel", body, &res); err != nil {
		return nil, err
	}
	if res.HasErrors {
		return nil, notifyErr(res.Notifications)
	}
	return g.download(ctx, res.ShipmentLabel.LabelURL)
}

// Cancel: Aramex has no API to cancel a booked shipment.
func (g *Aramex) Cancel(context.Context, Creds, bool, Shipment) error { return ErrUnsupported }

// aramexStatus reads Aramex's update descriptions.
func aramexStatus(e Event) Status {
	d := strings.ToLower(e.Description)
	switch {
	case strings.Contains(d, "returned to shipper") || strings.Contains(d, "return to shipper"):
		return StatusReturned
	case strings.Contains(d, "delivered") && !strings.Contains(d, "not delivered") && !strings.Contains(d, "undelivered"):
		return StatusDelivered
	case strings.Contains(d, "collected by consignee"):
		return StatusDelivered
	case strings.Contains(d, "out for delivery") || strings.Contains(d, "with delivery courier"):
		return StatusOut
	case strings.Contains(d, "attempt") || strings.Contains(d, "not available") || strings.Contains(d, "refused") || strings.Contains(d, "not delivered") ||
		strings.Contains(d, "undelivered"):
		return StatusAttempted
	case strings.Contains(d, "record created") || strings.Contains(d, "shipment data received"):
		return StatusNone
	}
	return StatusInTransit
}

func (g *Aramex) Track(ctx context.Context, c Creds, test bool, s Shipment) (Tracking, error) {
	var res struct {
		HasErrors       bool                 `json:"HasErrors"`
		Notifications   []aramexNotification `json:"Notifications"`
		TrackingResults []struct {
			Key   string `json:"Key"`
			Value []struct {
				UpdateCode        string `json:"UpdateCode"`
				UpdateDescription string `json:"UpdateDescription"`
				UpdateDateTime    string `json:"UpdateDateTime"`
				UpdateLocation    string `json:"UpdateLocation"`
				Comments          string `json:"Comments"`
			} `json:"Value"`
		} `json:"TrackingResults"`
	}
	body := map[string]any{"ClientInfo": g.clientInfo(c), "Transaction": map[string]string{"Reference1": s.Ref}, "Shipments": []string{s.Tracking},
		"GetLastTrackingUpdateOnly": false}
	if err := g.call(ctx, test, "/tracking/service_1_0.svc/json/TrackShipments", body, &res); err != nil {
		return Tracking{}, err
	}
	if res.HasErrors {
		return Tracking{}, notifyErr(res.Notifications)
	}
	var events []Event
	for _, r := range res.TrackingResults {
		if r.Key != s.Tracking {
			continue
		}
		for _, u := range r.Value {
			events = append(events, Event{At: parseJSONDate(u.UpdateDateTime), Code: u.UpdateCode, Description: u.UpdateDescription, Location: u.UpdateLocation})
		}
	}
	return tracked(events, aramexStatus), nil
}
