package payments

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SkipCash (Qatar): the buyer pays on SkipCash's hosted page, so card data
// never reaches us (PCI SAQ A, specs 12 §1). We create a payment, redirect
// to its payUrl, and confirm by asking SkipCash for the status — never by
// trusting the return URL's parameters or the webhook's body.

const (
	SkipCashSandboxURL = "https://skipcashtest.azurewebsites.net"
	SkipCashLiveURL    = "https://api.skipcash.app"

	// SkipCash payment statuses.
	skipCashNew       = 0
	skipCashPending   = 1
	skipCashPaid      = 2
	skipCashCancelled = 3
	skipCashFailed    = 4
	skipCashRejected  = 5
)

// SkipCash talks to the SkipCash API. BaseURLs are overridable for tests.
type SkipCash struct {
	HTTP       *http.Client
	SandboxURL string
	LiveURL    string
}

func NewSkipCash() *SkipCash {
	return &SkipCash{HTTP: &http.Client{Timeout: 15 * time.Second}, SandboxURL: SkipCashSandboxURL, LiveURL: SkipCashLiveURL}
}

func (g *SkipCash) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderSkipCash, Name: "SkipCash", Kind: "cards", Countries: []string{"QA"}, Currencies: []string{"QAR"},
		Methods: []string{"visa", "mastercard", "apple_pay"},
		Fields: []Field{{Key: "client_id", Secret: true, Required: true}, {Key: "key_id", Secret: true, Required: true},
			{Key: "key_secret", Secret: true, Required: true}, {Key: "webhook_key", Secret: true}},
		Webhook: true, ReturnURL: true, SignupURL: "https://skipcash.app", DocsURL: "https://dev.skipcash.app/doc/api-integration/",
		Title: "Credit / debit card", Description: "You'll be redirected to SkipCash to pay securely."}
}

// Check catches the mix-ups merchants make copying from the portal.
func (g *SkipCash) Check(c Creds, _ bool) error {
	switch {
	case c["client_id"] == c["key_id"]:
		return fieldErr("client_id", "is_key_id", "This is the Key ID. Enter the Client ID from your SkipCash portal.")
	case c["key_secret"] == c["webhook_key"]:
		return fieldErr("key_secret", "is_webhook_key", "This is the webhook key. Enter the Key secret, the long value next to the Key ID in your SkipCash portal.")
	}
	return nil
}

func (g *SkipCash) Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error) {
	// A saved card (https://dev.skipcash.app/doc/tokenization/): SkipCash's
	// page shows it, and the buyer only confirms with their bank's code.
	var extra map[string]any
	if p.CardToken != "" {
		extra = map[string]any{"tokenId": p.CardToken}
	}
	ref, payURL, err := g.createWith(ctx, c, test, SkipCashPayment{Amount: decimal(p.Amount, p.Currency), FirstName: cmpOr(p.FirstName, "Customer"),
		LastName: orDash(p.LastName), Phone: p.Phone, Email: p.Email, Street: orDash(p.Street), City: orDash(p.City),
		State: cmpOr(p.State, orDash(p.City)), Country: cmpOr(p.Country, "QA"), PostalCode: p.Zip, TransactionID: p.AttemptID}, extra)
	return Session{Ref: ref, RedirectURL: payURL}, err
}

// ReturnRef: SkipCash appends ?id={payment id}; the status in the URL can be
// altered by the shopper, so only the id is used.
func (g *SkipCash) ReturnRef(r *http.Request, _ func() (Creds, bool)) (string, *StatusResult) {
	ref := r.URL.Query().Get("id")
	if _, err := uuid.Parse(ref); err != nil {
		return "", nil
	}
	return ref, nil
}

func (g *SkipCash) Webhook(c Creds, h http.Header, body []byte) (Webhook, error) {
	var ev SkipCashWebhook
	if err := json.Unmarshal(body, &ev); err != nil || ev.PaymentID == "" {
		return Webhook{}, errors.New("not a SkipCash webhook")
	}
	return Webhook{Ref: ev.PaymentID, EventID: ev.PaymentID + ":" + ev.StatusID.String(), SigOK: ev.Verify(c["webhook_key"], h.Get("Authorization"))}, nil
}

func (g *SkipCash) base(test bool) string {
	if test {
		return g.SandboxURL
	}
	return g.LiveURL
}

// signature is SkipCash's request signature: HMAC-SHA256 (base64) over
// "Key=value" pairs joined by commas, in this exact order, with empty values
// left out entirely.
func signature(secret string, fields [][2]string) string {
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if f[1] != "" {
			parts = append(parts, f[0]+"="+f[1])
		}
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(strings.Join(parts, ",")))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

// SkipCashPayment is what the buyer pays and who they are.
type SkipCashPayment struct {
	Amount        string // decimal, "115.00"
	FirstName     string
	LastName      string
	Phone         string
	Email         string
	Street        string
	City          string
	State         string
	Country       string
	PostalCode    string
	TransactionID string // ours: the payment attempt id
}

type skipCashResponse struct {
	HasError     bool            `json:"hasError"`
	ErrorMessage string          `json:"errorMessage"`
	ResultObj    json.RawMessage `json:"resultObj"`
}

// create starts a payment and returns SkipCash's payment id and pay URL.
func (g *SkipCash) create(ctx context.Context, c Creds, test bool, p SkipCashPayment) (ref, payURL string, err error) {
	return g.createWith(ctx, c, test, p, nil)
}

// createWith also sends extra body fields, which SkipCash doesn't sign
// (recurring settings, webhookUrl, returnUrl).
func (g *SkipCash) createWith(ctx context.Context, c Creds, test bool, p SkipCashPayment, extra map[string]any) (ref, payURL string, err error) {
	uid := uuid.NewString()
	if p.PostalCode == "" {
		p.PostalCode = "00000" // Qatar has no postal codes; SkipCash requires the field
	}
	p.State = stateCode(p.State, p.City, p.Country)
	// SkipCash rejects any field over its limit (manual 2.1): long names
	// and two-line addresses are cut rather than failing the payment.
	p.FirstName, p.LastName, p.Email = clip(p.FirstName, 60), clip(p.LastName, 60), clip(p.Email, 255)
	p.Phone = clip(strings.Map(func(r rune) rune {
		if strings.ContainsRune(" -().", r) {
			return -1
		}
		return r
	}, p.Phone), 15)
	p.Street, p.City, p.Country = clip(p.Street, 60), clip(p.City, 50), clip(strings.ToUpper(p.Country), 2)
	p.PostalCode, p.TransactionID = clip(p.PostalCode, 10), clip(p.TransactionID, 40)
	auth := signature(c["key_secret"], [][2]string{
		{"Uid", uid}, {"KeyId", c["key_id"]}, {"Amount", p.Amount}, {"FirstName", p.FirstName}, {"LastName", p.LastName},
		{"Phone", p.Phone}, {"Email", p.Email}, {"Street", p.Street}, {"City", p.City}, {"State", p.State},
		{"Country", p.Country}, {"PostalCode", p.PostalCode}, {"TransactionId", p.TransactionID},
	})
	fields := map[string]any{
		"uid": uid, "keyId": c["key_id"], "amount": p.Amount, "firstName": p.FirstName, "lastName": p.LastName, "phone": p.Phone,
		"email": p.Email, "street": p.Street, "city": p.City, "state": p.State, "country": p.Country, "postalCode": p.PostalCode,
		"transactionId": p.TransactionID,
	}
	for k, v := range extra {
		fields[k] = v
	}
	body, _ := json.Marshal(fields)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base(test)+"/api/v1/payments", bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	var res struct {
		ID     string `json:"id"`
		PayURL string `json:"payUrl"`
	}
	if err := g.do(req, &res); err != nil {
		return "", "", err
	}
	if res.PayURL == "" || res.ID == "" {
		return "", "", &GatewayError{Provider: ProviderSkipCash, Code: "no_pay_url", Message: "SkipCash didn't return a payment page."}
	}
	return res.ID, res.PayURL, nil
}

// clip shortens s to n characters (not bytes: Arabic names stay whole
// letters), without trailing spaces.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		s = strings.TrimSpace(string(r[:n]))
	}
	return s
}

// qatarMunicipalities maps Qatari city names to their
// ISO 3166-2:QA codes.
var qatarMunicipalities = map[string]string{
	"doha": "DA", "al rayyan": "RA", "al wakrah": "WA", "umm salal": "US", "al khor": "KH",
	"al daayen": "ZA", "al shamal": "MS", "al sheehaniya": "SH",
}

// stateCode fits SkipCash's State field, which takes at most 2 characters.
// Qatar has no states, so the city's municipality code stands in.
func stateCode(state, city, country string) string {
	state = strings.TrimSpace(state)
	if n := len([]rune(state)); n > 0 && n <= 2 {
		return strings.ToUpper(state)
	}
	if strings.EqualFold(country, "QA") {
		if c, ok := qatarMunicipalities[strings.ToLower(strings.TrimSpace(city))]; ok {
			return c
		}
		return "DA"
	}
	for _, v := range []string{state, city} {
		if r := []rune(strings.TrimSpace(v)); len(r) >= 2 {
			return strings.ToUpper(string(r[:2]))
		}
	}
	return "NA"
}

// Status asks SkipCash for a payment's state (authenticated with the client id).
func (g *SkipCash) Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error) {
	if _, err := uuid.Parse(ref); err != nil {
		return StatusResult{}, &GatewayError{Provider: ProviderSkipCash, Code: "bad_reference", Message: "Not a SkipCash payment id."}
	}
	// The host is configuration (sandbox or live), the path a validated id.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base(test)+"/api/v1/payments/"+url.PathEscape(ref), nil) //nolint:gosec // see above
	if err != nil {
		return StatusResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c["client_id"])
	var res struct {
		ID            string      `json:"id"`
		StatusID      int         `json:"statusId"`
		Amount        json.Number `json:"amount"`
		TransactionID string      `json:"transactionId"`
		VisaID        string      `json:"visaId"`
		TokenID       string      `json:"tokenId"` // the buyer saved their card
	}
	if err := g.do(req, &res); err != nil {
		return StatusResult{}, err
	}
	out := StatusResult{Ref: res.ID, AttemptID: res.TransactionID, Amount: res.Amount.String(), Currency: "QAR", Raw: map[string]any{"id": res.ID, "status_id": res.StatusID, "amount": res.Amount.String(),
		"transaction_id": res.TransactionID, "visa_id": res.VisaID}}
	if t := strings.TrimSpace(res.TokenID); t != "" && !strings.EqualFold(t, "NA") {
		out.CardToken = t
	}
	switch res.StatusID {
	case skipCashPaid:
		out.State = "paid"
	case skipCashCancelled:
		out.State = "cancelled"
	case skipCashFailed, skipCashRejected:
		out.State = "failed"
	case skipCashNew, skipCashPending:
		out.State = "pending"
	default: // refunds and anything newer: not a settled payment
		out.State = "pending"
	}
	return out, nil
}

// TestConnection checks both credentials SkipCash uses. The client id: an
// unknown payment id answers "not found" for a valid one and 401/403
// otherwise. The key id and secret: a signed payment request with a State
// SkipCash refuses (over 2 characters), so a good signature gets a
// validation error and no payment is ever created, a bad one gets 401.
func (g *SkipCash) TestConnection(ctx context.Context, c Creds, test bool) error {
	if _, err := g.Status(ctx, c, test, uuid.NewString()); probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderSkipCash, Code: ge.Code, Message: "SkipCash rejected the Client ID."}
		}
		return err
	}
	uid := uuid.NewString()
	fields := [][2]string{{"Uid", uid}, {"KeyId", c["key_id"]}, {"Amount", "1.00"}, {"FirstName", "Connection"}, {"LastName", "Test"},
		{"Phone", "+97400000000"}, {"Email", "test@example.com"}, {"Street", "-"}, {"City", "Doha"}, {"State", "invalid"},
		{"Country", "QA"}, {"PostalCode", "00000"}, {"TransactionId", uid}}
	body := map[string]string{}
	for _, f := range fields {
		body[strings.ToLower(f[0][:1])+f[0][1:]] = f[1]
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base(test)+"/api/v1/payments", bytes.NewReader(raw)) //nolint:gosec // the provider's configured host (sandbox or live), never user input
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", signature(c["key_secret"], fields))
	if err := probeErr(g.do(req, nil)); err != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderSkipCash, Code: ge.Code, Message: "SkipCash rejected the Key ID or Key secret."}
		}
		return err
	}
	return nil
}

func (g *SkipCash) do(req *http.Request, into any) error {
	resp, err := g.HTTP.Do(req) //nolint:gosec // requests only go to the configured SkipCash host
	if err != nil {
		return &netError{ProviderSkipCash, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &GatewayError{Provider: ProviderSkipCash, Code: "unauthorized", Message: "SkipCash rejected the credentials."}
	}
	var env skipCashResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		return &GatewayError{Provider: ProviderSkipCash, Code: "bad_response", Message: fmt.Sprintf("Unexpected response from SkipCash (HTTP %d).", resp.StatusCode)}
	}
	if resp.StatusCode >= 300 || env.HasError {
		msg := env.ErrorMessage
		if msg == "" {
			msg = fmt.Sprintf("SkipCash returned HTTP %d.", resp.StatusCode)
		}
		return &GatewayError{Provider: ProviderSkipCash, Code: "gateway_error", Message: msg}
	}
	if into != nil && len(env.ResultObj) > 0 {
		return json.Unmarshal(env.ResultObj, into)
	}
	return nil
}

// WebhookSignature: SkipCash signs webhooks with the merchant's webhook key
// over "PaymentId=…,Amount=…,StatusId=…,TransactionId=…,Custom1=…,VisaId=…".
// We record whether it matched; the payment itself is always re-checked
// with Status, so a forged webhook can't mark anything paid.
type SkipCashWebhook struct {
	PaymentID     string      `json:"PaymentId"`
	Amount        json.Number `json:"Amount"`
	StatusID      json.Number `json:"StatusId"`
	TransactionID string      `json:"TransactionId"`
	Custom1       string      `json:"Custom1"`
	VisaID        string      `json:"VisaId"`
}

func (w SkipCashWebhook) Verify(webhookKey, header string) bool {
	if webhookKey == "" || header == "" {
		return false
	}
	want := signature(webhookKey, [][2]string{{"PaymentId", w.PaymentID}, {"Amount", w.Amount.String()}, {"StatusId", w.StatusID.String()},
		{"TransactionId", w.TransactionID}, {"Custom1", w.Custom1}, {"VisaId", w.VisaID}})
	return hmac.Equal([]byte(want), []byte(header))
}

// RepaysSavedCards: a saved card's tokenId goes on a new payment (OTP only).
func (g *SkipCash) RepaysSavedCards() bool { return true }
