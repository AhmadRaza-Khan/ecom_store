package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sooquna/sooquna/internal/platform/money"
)

// Tap Payments (GCC): cards, Apple Pay, mada, KNET, Benefit on Tap's hosted
// page (source "src_all"). One API host; the secret key decides test or live.
// Docs: https://developers.tap.company/reference/create-a-charge

const TapURL = "https://api.tap.company"

type Tap struct {
	HTTP    *http.Client
	BaseURL string
}

func NewTap() *Tap { return &Tap{HTTP: &http.Client{Timeout: 20 * time.Second}, BaseURL: TapURL} }

func (g *Tap) api() httpJSON { return httpJSON{provider: ProviderTap, client: g.HTTP} }

func (g *Tap) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderTap, Name: "Tap Payments", Kind: "cards",
		Countries:  []string{"QA", "KW", "SA", "AE", "BH", "OM", "EG", "JO"},
		Currencies: []string{"QAR", "KWD", "SAR", "AED", "BHD", "OMR", "EGP", "JOD", "USD", "EUR", "GBP"},
		Methods:    []string{"visa", "mastercard", "amex", "apple_pay", "mada", "knet", "benefit"},
		Fields:     []Field{{Key: "secret_key", Secret: true, Required: true}},
		Webhook:    false, // sent with each charge
		SignupURL:  "https://www.tap.company", DocsURL: "https://developers.tap.company/docs/getting-started",
		Title: "Credit / debit card", Description: "You'll be redirected to Tap to pay securely."}
}

func (g *Tap) Check(c Creds, test bool) error {
	k := c["secret_key"]
	switch {
	case k == "":
		return nil
	case test && !strings.HasPrefix(k, "sk_test_"):
		return fieldErr("secret_key", "not_test_key", "Test mode needs your test secret key (it starts with sk_test_).")
	case !test && !strings.HasPrefix(k, "sk_live_"):
		return fieldErr("secret_key", "not_live_key", "Live payments need your live secret key (it starts with sk_live_). Turn on test mode to use a test key.")
	}
	return nil
}

func (g *Tap) auth(c Creds) map[string]string {
	return map[string]string{"Authorization": "Bearer " + c["secret_key"]}
}

// tapPhone splits "+97455123456" into Tap's country code and number.
func tapPhone(p string) map[string]string {
	p = strings.TrimPrefix(strings.ReplaceAll(p, " ", ""), "+")
	for _, cc := range []string{"974", "965", "966", "971", "973", "968", "20", "962"} {
		if strings.HasPrefix(p, cc) && len(p) > len(cc)+5 {
			return map[string]string{"country_code": cc, "number": p[len(cc):]}
		}
	}
	return nil
}

type tapCharge struct {
	ID          string      `json:"id"`
	Status      string      `json:"status"`
	Amount      json.Number `json:"amount"`
	Currency    string      `json:"currency"`
	LiveMode    bool        `json:"live_mode"`
	Transaction struct {
		URL     string      `json:"url"`
		Created json.Number `json:"created"`
	} `json:"transaction"`
	Reference struct {
		Transaction string `json:"transaction"`
		Gateway     string `json:"gateway"`
		Payment     string `json:"payment"`
	} `json:"reference"`
	Response struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"response"`
}

func (g *Tap) Create(ctx context.Context, c Creds, _ bool, p Payment) (Session, error) {
	customer := map[string]any{"first_name": cmpOr(p.FirstName, "Customer"), "last_name": p.LastName}
	if p.Email != "" {
		customer["email"] = p.Email
	}
	if ph := tapPhone(p.Phone); ph != nil {
		customer["phone"] = ph
	}
	body := map[string]any{
		"amount": json.Number(decimal(p.Amount, p.Currency)), "currency": p.Currency, "customer_initiated": true, "threeDSecure": true,
		"save_card": false, "description": p.StoreName, "customer": customer, "source": map[string]string{"id": "src_all"},
		"reference": map[string]string{"transaction": p.AttemptID, "order": p.AttemptID, "idempotent": p.AttemptID},
		"redirect":  map[string]string{"url": p.ReturnURL}, "post": map[string]string{"url": p.WebhookURL},
		"metadata": map[string]string{"attempt": p.AttemptID},
	}
	var res tapCharge
	if err := g.api().do(ctx, http.MethodPost, g.BaseURL+"/v2/charges", g.auth(c), body, &res); err != nil {
		return Session{}, err
	}
	if res.ID == "" || res.Transaction.URL == "" {
		return Session{}, &GatewayError{Provider: ProviderTap, Code: "no_pay_url", Message: cmpOr(res.Response.Message, "Tap didn't return a payment page.")}
	}
	return Session{Ref: res.ID, RedirectURL: res.Transaction.URL}, nil
}

var tapID = regexp.MustCompile(`^chg_[A-Za-z0-9]{6,64}$`)

// ReturnRef: Tap appends ?tap_id={charge id}.
func (g *Tap) ReturnRef(r *http.Request, _ func() (Creds, bool)) (string, *StatusResult) {
	if id := r.URL.Query().Get("tap_id"); tapID.MatchString(id) {
		return id, nil
	}
	return "", nil
}

func tapState(status string) string {
	switch strings.ToUpper(status) {
	case "CAPTURED":
		return "paid"
	case "AUTHORIZED":
		return "authorized"
	case "INITIATED", "IN_PROGRESS", "":
		return "pending"
	case "ABANDONED", "CANCELLED":
		return "cancelled"
	}
	return "failed" // FAILED, DECLINED, RESTRICTED, VOID, TIMEDOUT, UNKNOWN
}

func (g *Tap) Status(ctx context.Context, c Creds, _ bool, ref string) (StatusResult, error) {
	if !tapID.MatchString(ref) {
		return StatusResult{}, &GatewayError{Provider: ProviderTap, Code: "bad_reference", Message: "Not a Tap charge id."}
	}
	var res tapCharge
	if err := g.api().do(ctx, http.MethodGet, g.BaseURL+"/v2/charges/"+url.PathEscape(ref), g.auth(c), nil, &res); err != nil {
		return StatusResult{}, err
	}
	return StatusResult{State: tapState(res.Status), Ref: res.ID, AttemptID: res.Reference.Transaction, Amount: res.Amount.String(), Currency: res.Currency,
		Raw: map[string]any{"id": res.ID, "status": res.Status, "amount": res.Amount.String(), "currency": res.Currency,
			"response_code": res.Response.Code, "response_message": res.Response.Message, "live_mode": res.LiveMode}}, nil
}

// TestConnection looks up a charge that doesn't exist: a good key gets "not
// found", a bad one 401.
func (g *Tap) TestConnection(ctx context.Context, c Creds, test bool) error {
	_, err := g.Status(ctx, c, test, "chg_connectiontest0000")
	if probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderTap, Code: ge.Code, Message: "Tap rejected the secret key."}
		}
		return err
	}
	return nil
}

// Webhook: Tap posts the charge with a "hashstring" header, HMAC-SHA256
// (hex) with the secret key over x_id…x_created. The charge is re-checked
// with Status either way.
func (g *Tap) Webhook(c Creds, h http.Header, body []byte) (Webhook, error) {
	var ch tapCharge
	if err := json.Unmarshal(body, &ch); err != nil || !tapID.MatchString(ch.ID) {
		return Webhook{}, errors.New("not a Tap charge")
	}
	amount := fixed(ch.Amount.String(), ch.Currency)
	s := "x_id" + ch.ID + "x_amount" + amount + "x_currency" + ch.Currency + "x_gateway_reference" + ch.Reference.Gateway +
		"x_payment_reference" + ch.Reference.Payment + "x_status" + ch.Status + "x_created" + ch.Transaction.Created.String()
	m := hmac.New(sha256.New, []byte(c["secret_key"]))
	m.Write([]byte(s))
	want := hex.EncodeToString(m.Sum(nil))
	got := strings.ToLower(h.Get("hashstring"))
	return Webhook{Ref: ch.ID, EventID: ch.ID + ":" + ch.Status, SigOK: c["secret_key"] != "" && hmac.Equal([]byte(want), []byte(got))}, nil
}

// fixed rounds a provider's decimal to the currency's minor units
// ("100.5" QAR is "100.50"; KWD has three decimals).
func fixed(dec, currency string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(dec), 64)
	if err != nil {
		return dec
	}
	exp, err := money.Currency(currency).Exponent()
	if err != nil {
		exp = 2
	}
	return strconv.FormatFloat(f, 'f', exp, 64)
}
