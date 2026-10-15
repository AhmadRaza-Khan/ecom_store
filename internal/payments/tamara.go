package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Tamara (Saudi Arabia, UAE, Kuwait, Bahrain, Oman): pay later in
// instalments. The buyer applies on Tamara's page; an approved order is
// authorised by us (Tamara then guarantees the payment and captures it at
// the latest after 21 days). Docs: https://docs.tamara.co

const (
	TamaraSandboxURL = "https://api-sandbox.tamara.co"
	TamaraLiveURL    = "https://api.tamara.co"
)

type Tamara struct {
	HTTP                *http.Client
	SandboxURL, LiveURL string
}

func NewTamara() *Tamara {
	return &Tamara{HTTP: &http.Client{Timeout: 20 * time.Second}, SandboxURL: TamaraSandboxURL, LiveURL: TamaraLiveURL}
}

func (g *Tamara) api() httpJSON { return httpJSON{provider: ProviderTamara, client: g.HTTP} }

func (g *Tamara) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderTamara, Name: "Tamara", Kind: "pay_later", Countries: []string{"SA", "AE", "KW", "BH", "OM"},
		Currencies: []string{"SAR", "AED", "KWD", "BHD", "OMR"}, Methods: []string{"tamara"},
		Fields:  []Field{{Key: "api_token", Secret: true, Required: true}, {Key: "notification_token", Secret: true}},
		Webhook: true, SignupURL: "https://tamara.co/business", DocsURL: "https://docs.tamara.co",
		Title: "Pay later with Tamara", Description: "Split your purchase into interest-free payments. You'll be redirected to Tamara."}
}

func (g *Tamara) Check(Creds, bool) error { return nil }

func (g *Tamara) base(test bool) string {
	if test {
		return g.SandboxURL
	}
	return g.LiveURL
}

func (g *Tamara) auth(c Creds) map[string]string {
	return map[string]string{"Authorization": "Bearer " + c["api_token"]}
}

var tamaraCountry = map[string]string{"SAR": "SA", "AED": "AE", "KWD": "KW", "BHD": "BH", "OMR": "OM"}

type tamaraMoney struct {
	Amount   json.Number `json:"amount"`
	Currency string      `json:"currency"`
}

func (g *Tamara) money(amount int64, currency string) tamaraMoney {
	return tamaraMoney{Amount: json.Number(decimal(amount, currency)), Currency: currency}
}

func (g *Tamara) Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error) {
	items := make([]map[string]any, 0, len(p.Lines))
	for i, l := range p.Lines {
		ref := cmpOr(l.SKU, p.AttemptID+"-"+string(rune('a'+i%26)))
		items = append(items, map[string]any{"reference_id": ref, "type": "Physical", "name": l.Title, "sku": ref, "quantity": l.Quantity,
			"unit_price": g.money(l.UnitPrice, p.Currency), "total_amount": g.money(l.Total, p.Currency)})
	}
	country := tamaraCountry[p.Currency]
	ship := map[string]string{"first_name": cmpOr(p.FirstName, "Customer"), "last_name": orDash(p.LastName), "line1": orDash(p.Street),
		"city": orDash(p.City), "country_code": cmpOr(p.Country, country), "phone_number": p.Phone}
	if a := p.ShipTo; a != nil {
		ship = map[string]string{"first_name": cmpOr(a.FirstName, "Customer"), "last_name": orDash(a.LastName), "line1": orDash(a.Street),
			"city": orDash(a.City), "country_code": cmpOr(a.Country, country), "phone_number": cmpOr(a.Phone, p.Phone)}
	}
	locale := "en_US"
	if p.Lang == "ar" {
		locale = "ar_SA"
	}
	body := map[string]any{
		"order_reference_id": p.AttemptID, "order_number": p.AttemptID, "description": cmpOr(p.StoreName, "Order"), "country_code": country,
		"payment_type": "PAY_BY_INSTALMENTS", "instalments": 3, "locale": locale,
		"total_amount": g.money(p.Amount, p.Currency), "shipping_amount": g.money(p.Shipping, p.Currency), "tax_amount": g.money(p.Tax, p.Currency),
		"items":            items,
		"consumer":         map[string]string{"first_name": cmpOr(p.FirstName, "Customer"), "last_name": orDash(p.LastName), "phone_number": p.Phone, "email": p.Email},
		"shipping_address": ship,
		"merchant_url":     map[string]string{"success": p.ReturnURL, "failure": p.ReturnURL, "cancel": p.CancelURL, "notification": p.WebhookURL},
	}
	if p.Discount > 0 {
		body["discount"] = map[string]any{"name": "Discount", "amount": g.money(p.Discount, p.Currency)}
	}
	var res struct {
		OrderID     string `json:"order_id"`
		CheckoutURL string `json:"checkout_url"`
	}
	if err := g.api().do(ctx, http.MethodPost, g.base(test)+"/checkout", g.auth(c), body, &res); err != nil {
		return Session{}, err
	}
	if res.OrderID == "" || res.CheckoutURL == "" {
		return Session{}, &GatewayError{Provider: ProviderTamara, Code: "no_pay_url", Message: "Tamara didn't return a checkout page."}
	}
	return Session{Ref: res.OrderID, RedirectURL: res.CheckoutURL}, nil
}

// ReturnRef: Tamara appends ?orderId=…&paymentStatus=…; only the id is used.
func (g *Tamara) ReturnRef(r *http.Request, _ func() (Creds, bool)) (string, *StatusResult) {
	if id := r.URL.Query().Get("orderId"); uuid.Validate(id) == nil {
		return id, nil
	}
	return "", nil
}

func tamaraState(status string) string {
	switch strings.ToLower(status) {
	case "authorised", "partially_captured", "fully_captured":
		return "paid"
	case "approved":
		return "authorized"
	case "declined":
		return "failed"
	case "expired", "canceled", "cancelled":
		return "cancelled"
	}
	return "pending" // new
}

func (g *Tamara) Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error) {
	if uuid.Validate(ref) != nil {
		return StatusResult{}, &GatewayError{Provider: ProviderTamara, Code: "bad_reference", Message: "Not a Tamara order id."}
	}
	var res struct {
		OrderID          string      `json:"order_id"`
		OrderReferenceID string      `json:"order_reference_id"`
		Status           string      `json:"status"`
		TotalAmount      tamaraMoney `json:"total_amount"`
	}
	if err := g.api().do(ctx, http.MethodGet, g.base(test)+"/orders/"+url.PathEscape(ref), g.auth(c), nil, &res); err != nil {
		return StatusResult{}, err
	}
	return StatusResult{State: tamaraState(res.Status), Ref: res.OrderID, AttemptID: res.OrderReferenceID, Amount: res.TotalAmount.Amount.String(),
		Currency: res.TotalAmount.Currency, Raw: map[string]any{"order_id": res.OrderID, "status": res.Status, "amount": res.TotalAmount.Amount.String(),
			"currency": res.TotalAmount.Currency}}, nil
}

// Settle authorises an approved order (Tamara holds it until we do).
func (g *Tamara) Settle(ctx context.Context, c Creds, test bool, ref string, _ StatusResult) (StatusResult, error) {
	if err := g.api().do(ctx, http.MethodPost, g.base(test)+"/orders/"+url.PathEscape(ref)+"/authorise", g.auth(c), nil, nil); err != nil {
		return StatusResult{}, err
	}
	return g.Status(ctx, c, test, ref)
}

func (g *Tamara) TestConnection(ctx context.Context, c Creds, test bool) error {
	_, err := g.Status(ctx, c, test, uuid.NewString())
	if probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderTamara, Code: ge.Code, Message: "Tamara rejected the API token."}
		}
		return err
	}
	return nil
}

// Webhook: Tamara signs notifications with a JWT (HS256, the notification
// token) in the Authorization header.
func (g *Tamara) Webhook(c Creds, h http.Header, body []byte) (Webhook, error) {
	var ev struct {
		OrderID   string `json:"order_id"`
		EventType string `json:"event_type"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || uuid.Validate(ev.OrderID) != nil {
		return Webhook{}, errors.New("not a Tamara notification")
	}
	token := strings.TrimPrefix(h.Get("Authorization"), "Bearer ")
	return Webhook{Ref: ev.OrderID, EventID: ev.OrderID + ":" + ev.EventType, SigOK: verifyHS256(token, c["notification_token"])}, nil
}

// verifyHS256 checks a JWT's HMAC-SHA256 signature (and its expiry, if set).
func verifyHS256(token, key string) bool {
	parts := strings.Split(token, ".")
	if key == "" || len(parts) != 3 {
		return false
	}
	var head struct {
		Alg string `json:"alg"`
	}
	if raw, err := base64.RawURLEncoding.DecodeString(parts[0]); err != nil || json.Unmarshal(raw, &head) != nil || head.Alg != "HS256" {
		return false
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, m.Sum(nil)) {
		return false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil && json.Unmarshal(raw, &claims) == nil && claims.Exp > 0 {
		return time.Now().Unix() < claims.Exp
	}
	return true
}
