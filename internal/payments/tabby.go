package payments

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Tabby (UAE, Saudi Arabia): pay later in 4 interest-free payments. The
// buyer applies on Tabby's page; an approved payment is AUTHORIZED and we
// capture it at once (Tabby pays the merchant; the buyer pays Tabby). The
// API host follows the store's country (AED: tabby.ai, SAR: tabby.sa); test
// keys (sk_test_…) use the same hosts. Docs: https://docs.tabby.ai

type Tabby struct {
	HTTP *http.Client
	// BaseURL overrides both hosts (tests).
	BaseURL string
}

func NewTabby() *Tabby { return &Tabby{HTTP: &http.Client{Timeout: 20 * time.Second}} }

func (g *Tabby) api() httpJSON { return httpJSON{provider: ProviderTabby, client: g.HTTP} }

func (g *Tabby) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderTabby, Name: "Tabby", Kind: "pay_later", Countries: []string{"AE", "SA"}, Currencies: []string{"AED", "SAR"},
		Methods:   []string{"tabby"},
		Fields:    []Field{{Key: "secret_key", Secret: true, Required: true}, {Key: "merchant_code", Required: true}},
		SignupURL: "https://tabby.ai/business", DocsURL: "https://docs.tabby.ai",
		Title: "Pay later with Tabby", Description: "Split your purchase into 4 interest-free payments. You'll be redirected to Tabby."}
}

func (g *Tabby) Check(c Creds, test bool) error {
	k := c["secret_key"]
	switch {
	case k == "":
		return nil
	case test && !strings.HasPrefix(k, "sk_test_"):
		return fieldErr("secret_key", "not_test_key", "Test mode needs your Tabby test secret key (it starts with sk_test_).")
	case !test && strings.HasPrefix(k, "sk_test_"):
		return fieldErr("secret_key", "not_live_key", "This is a test key. Turn on test mode, or enter your live secret key.")
	}
	return nil
}

func (g *Tabby) base(currency string) string {
	switch {
	case g.BaseURL != "":
		return g.BaseURL
	case currency == "SAR":
		return "https://api.tabby.sa"
	}
	return "https://api.tabby.ai"
}

func (g *Tabby) auth(c Creds) map[string]string {
	return map[string]string{"Authorization": "Bearer " + c["secret_key"]}
}

type tabbyPayment struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Order    struct {
		ReferenceID string `json:"reference_id"`
	} `json:"order"`
}

func (g *Tabby) Create(ctx context.Context, c Creds, _ bool, p Payment) (Session, error) {
	items := make([]map[string]any, 0, len(p.Lines))
	for _, l := range p.Lines {
		items = append(items, map[string]any{"title": l.Title, "quantity": l.Quantity, "unit_price": decimal(l.UnitPrice, p.Currency),
			"reference_id": cmpOr(l.SKU, l.Title), "category": "General"})
	}
	addr := map[string]string{"city": orDash(p.City), "address": orDash(p.Street), "zip": cmpOr(p.Zip, "00000")}
	if a := p.ShipTo; a != nil {
		addr = map[string]string{"city": orDash(a.City), "address": orDash(a.Street), "zip": cmpOr(a.Zip, "00000")}
	}
	lang := "en"
	if p.Lang == "ar" {
		lang = "ar"
	}
	body := map[string]any{
		"payment": map[string]any{
			"amount": decimal(p.Amount, p.Currency), "currency": p.Currency, "description": p.StoreName,
			"buyer":            map[string]string{"name": strings.TrimSpace(cmpOr(p.FirstName+" "+p.LastName, "Customer")), "email": p.Email, "phone": p.Phone},
			"shipping_address": addr,
			"order": map[string]any{"reference_id": p.AttemptID, "items": items, "tax_amount": decimal(p.Tax, p.Currency),
				"shipping_amount": decimal(p.Shipping, p.Currency), "discount_amount": decimal(p.Discount, p.Currency)},
			"buyer_history": map[string]any{"registered_since": time.Now().UTC().Format(time.RFC3339), "loyalty_level": 0},
			"order_history": []any{},
		},
		"lang": lang, "merchant_code": c["merchant_code"],
		"merchant_urls": map[string]string{"success": p.ReturnURL, "cancel": p.CancelURL, "failure": p.ReturnURL},
	}
	var res struct {
		Status        string       `json:"status"`
		Payment       tabbyPayment `json:"payment"`
		Configuration struct {
			AvailableProducts struct {
				Installments []struct {
					WebURL string `json:"web_url"`
				} `json:"installments"`
			} `json:"available_products"`
		} `json:"configuration"`
	}
	if err := g.api().do(ctx, http.MethodPost, g.base(p.Currency)+"/api/v2/checkout", g.auth(c), body, &res); err != nil {
		return Session{}, err
	}
	if res.Status == "rejected" || len(res.Configuration.AvailableProducts.Installments) == 0 {
		return Session{}, &GatewayError{Provider: ProviderTabby, Code: "rejected",
			Message: "Tabby can't offer pay later for this purchase. Choose another payment method."}
	}
	return Session{Ref: res.Payment.ID, RedirectURL: res.Configuration.AvailableProducts.Installments[0].WebURL}, nil
}

// ReturnRef: Tabby appends ?payment_id=….
func (g *Tabby) ReturnRef(r *http.Request, _ func() (Creds, bool)) (string, *StatusResult) {
	if id := r.URL.Query().Get("payment_id"); uuid.Validate(id) == nil {
		return id, nil
	}
	return "", nil
}

func tabbyState(status string) string {
	switch strings.ToUpper(status) {
	case "CLOSED":
		return "paid"
	case "AUTHORIZED":
		return "authorized"
	case "REJECTED":
		return "failed"
	case "EXPIRED":
		return "cancelled"
	}
	return "pending"
}

func (g *Tabby) get(ctx context.Context, c Creds, ref, currency string) (StatusResult, error) {
	if uuid.Validate(ref) != nil {
		return StatusResult{}, &GatewayError{Provider: ProviderTabby, Code: "bad_reference", Message: "Not a Tabby payment id."}
	}
	var res tabbyPayment
	if err := g.api().do(ctx, http.MethodGet, g.base(currency)+"/api/v2/payments/"+url.PathEscape(ref), g.auth(c), nil, &res); err != nil {
		return StatusResult{}, err
	}
	return StatusResult{State: tabbyState(res.Status), Ref: res.ID, AttemptID: res.Order.ReferenceID, Amount: res.Amount, Currency: res.Currency,
		Raw: map[string]any{"id": res.ID, "status": res.Status, "amount": res.Amount, "currency": res.Currency}}, nil
}

// Status asks the host of the store's region (its currency).
func (g *Tabby) Status(ctx context.Context, c Creds, _ bool, ref string) (StatusResult, error) {
	return g.get(ctx, c, ref, c[storeCurrency])
}

// Settle captures an authorised payment in full.
func (g *Tabby) Settle(ctx context.Context, c Creds, _ bool, ref string, st StatusResult) (StatusResult, error) {
	var res tabbyPayment
	if err := g.api().do(ctx, http.MethodPost, g.base(st.Currency)+"/api/v2/payments/"+url.PathEscape(ref)+"/captures", g.auth(c),
		map[string]string{"amount": st.Amount, "reference_id": st.AttemptID}, &res); err != nil {
		return st, err
	}
	return g.get(ctx, c, ref, st.Currency)
}

// TestConnection looks up a payment that doesn't exist: a good key gets
// "not found", a bad one 401.
func (g *Tabby) TestConnection(ctx context.Context, c Creds, test bool) error {
	_, err := g.Status(ctx, c, test, uuid.NewString())
	if probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderTabby, Code: ge.Code, Message: "Tabby rejected the secret key."}
		}
		return err
	}
	return nil
}
