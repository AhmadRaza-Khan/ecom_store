package payments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// QNB (Qatar): card payments, Apple Pay and Google Pay on QNB's Hosted
// Checkout, the Mastercard Gateway (MPGS) page QNB gives its merchants.
// The bank sends a merchant ID, an API password (Merchant Administration ›
// Admin › Integration Settings) and its gateway address; test merchant IDs
// start with TEST. The payment is the gateway order, keyed by our attempt
// id, and is confirmed by reading that order (Retrieve Order), never from
// the return alone.
// Docs: https://test-gateway.mastercard.com/api/documentation/integrationGuidelines/hostedCheckout/integrationModelHostedCheckout.html

const qnbAPIVersion = "100"

type QNB struct {
	HTTP *http.Client
	// AllowHost lets tests use a local server instead of *.mastercard.com.
	AllowHost func(host string) bool
}

func NewQNB() *QNB { return &QNB{HTTP: &http.Client{Timeout: 20 * time.Second}} }

func (g *QNB) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderQNB, Name: "QNB", Kind: "cards", Countries: []string{"QA"}, Currencies: []string{"QAR"},
		Methods: []string{"visa", "mastercard", "amex", "apple_pay", "google_pay"},
		Fields: []Field{{Key: "merchant_id", Required: true}, {Key: "api_password", Secret: true, Required: true},
			{Key: "gateway_url", Required: true}},
		SignupURL: "https://www.qnb.com/sites/qnb/qnbqatar/page/en/enecommercepayment.html",
		DocsURL:   "https://test-gateway.mastercard.com/api/documentation/integrationGuidelines/index.html",
		Title:     "Credit / debit card", Description: "You'll be redirected to QNB to pay securely."}
}

var qnbMerchantID = regexp.MustCompile(`^[A-Za-z0-9_-]{3,40}$`)

// qnbHost: the gateway address, only a Mastercard Gateway host (the server
// calls it, so it can't point anywhere else).
func (g *QNB) qnbHost(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return "", fieldErr("gateway_url", "invalid", "Enter the gateway address QNB sent you, like https://qnb.gateway.mastercard.com.")
	}
	host := strings.ToLower(u.Hostname())
	if g.AllowHost != nil && g.AllowHost(u.Host) {
		return u.Scheme + "://" + u.Host, nil
	}
	if u.Scheme != "https" || u.Port() != "" || !strings.HasSuffix(host, ".mastercard.com") || !strings.Contains(host, "gateway") {
		return "", fieldErr("gateway_url", "invalid", "Enter the gateway address QNB sent you: it ends in gateway.mastercard.com.")
	}
	return "https://" + host, nil
}

func (g *QNB) Check(c Creds, test bool) error {
	if v := c["gateway_url"]; v != "" {
		if _, err := g.qnbHost(v); err != nil {
			return err
		}
	}
	id := strings.TrimSpace(c["merchant_id"])
	switch {
	case id == "":
		return nil
	case !qnbMerchantID.MatchString(id):
		return fieldErr("merchant_id", "invalid", "The merchant ID is letters and numbers, as QNB sent it.")
	case test && !strings.HasPrefix(strings.ToUpper(id), "TEST"):
		return fieldErr("merchant_id", "not_test_id", "Test mode needs your test merchant ID (it starts with TEST).")
	case !test && strings.HasPrefix(strings.ToUpper(id), "TEST"):
		return fieldErr("merchant_id", "not_live_id", "This is a test merchant ID. Turn on test mode, or enter your live merchant ID.")
	}
	return nil
}

func (g *QNB) merchant(c Creds) string { return strings.TrimSpace(c["merchant_id"]) }

// qnbError is the gateway's error answer.
type qnbError struct {
	Result string `json:"result"`
	Error  struct {
		Cause       string `json:"cause"`
		Explanation string `json:"explanation"`
		Field       string `json:"field"`
	} `json:"error"`
}

var errQNBNoOrder = errors.New("qnb: order not found")

// call sends one request to the merchant's gateway with HTTP Basic auth
// (merchant.<id> and the API password).
func (g *QNB) call(ctx context.Context, c Creds, method, path string, body, into any) error {
	host, err := g.qnbHost(c["gateway_url"])
	if err != nil {
		return err
	}
	mid := g.merchant(c)
	u := host + "/api/rest/version/" + qnbAPIVersion + "/merchant/" + url.PathEscape(mid) + path
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd) //nolint:gosec // a *.mastercard.com host checked by qnbHost
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("merchant."+mid+":"+c["api_password"])))
	resp, err := g.HTTP.Do(req) //nolint:gosec // see above
	if err != nil {
		return &netError{ProviderQNB, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &GatewayError{Provider: ProviderQNB, Code: "unauthorized", Message: "The credentials were rejected."}
	}
	if resp.StatusCode >= 300 {
		var e qnbError
		_ = json.Unmarshal(raw, &e)
		msg := e.Error.Explanation
		if strings.Contains(strings.ToLower(msg), "unable to find order") || strings.Contains(strings.ToLower(msg), "order not found") {
			return errQNBNoOrder
		}
		if msg == "" {
			msg = errorText(raw, resp.StatusCode)
		}
		return &GatewayError{Provider: ProviderQNB, Code: "gateway_error", Message: msg}
	}
	if into != nil && len(raw) > 0 {
		return json.Unmarshal(raw, into)
	}
	return nil
}

// qnbText trims a value to the gateway's limit for a field.
func qnbText(s string, n int) string {
	s = strings.TrimSpace(s)
	for utf8.RuneCountInString(s) > n {
		r := []rune(s)
		s = string(r[:n])
	}
	return s
}

// Create starts a Hosted Checkout session (Initiate Checkout) for an order
// keyed by the attempt id; the buyer goes to the gateway's payment page.
func (g *QNB) Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error) {
	host, err := g.qnbHost(c["gateway_url"])
	if err != nil {
		return Session{}, err
	}
	locale := "en_US"
	if p.Lang == "ar" {
		locale = "ar_SA"
	}
	interaction := map[string]any{
		"operation": "PURCHASE", "returnUrl": p.ReturnURL, "cancelUrl": cmpOr(p.CancelURL, p.ReturnURL), "locale": locale,
		"merchant":       map[string]any{"name": qnbText(cmpOr(p.StoreName, "Store"), 40)},
		"displayControl": map[string]any{"billingAddress": "HIDE", "shipping": "HIDE", "customerEmail": "HIDE"},
	}
	body := map[string]any{
		"apiOperation": "INITIATE_CHECKOUT", "interaction": interaction,
		"order": map[string]any{"id": p.AttemptID, "reference": p.AttemptID, "amount": decimal(p.Amount, p.Currency), "currency": p.Currency,
			"description": qnbText(cmpOr(p.StoreName, "Order"), 127)},
	}
	if p.Email != "" {
		body["customer"] = map[string]any{"email": qnbText(p.Email, 128), "firstName": qnbText(p.FirstName, 50), "lastName": qnbText(p.LastName, 50)}
	}
	var res struct {
		Result  string `json:"result"`
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
		SuccessIndicator string `json:"successIndicator"`
	}
	if err := g.call(ctx, c, http.MethodPost, "/session", body, &res); err != nil {
		return Session{}, err
	}
	if res.Session.ID == "" {
		return Session{}, &GatewayError{Provider: ProviderQNB, Code: "no_session", Message: "QNB didn't start a payment session."}
	}
	return Session{Ref: p.AttemptID, RedirectURL: host + "/checkout/pay/" + url.PathEscape(res.Session.ID) + "?checkoutVersion=1.0.0"}, nil
}

func qnbState(status, result string) string {
	switch strings.ToUpper(status) {
	case "CAPTURED", "PARTIALLY_REFUNDED", "REFUNDED", "PARTIALLY_CAPTURED":
		return "paid"
	case "AUTHORIZED":
		return "authorized"
	case "CANCELLED":
		return "cancelled"
	case "FAILED", "DECLINED", "AUTHENTICATION_UNSUCCESSFUL", "VOID", "EXPIRED":
		return "failed"
	}
	if strings.EqualFold(result, "FAILURE") {
		return "failed"
	}
	return "pending" // AUTHENTICATION_INITIATED, AUTHENTICATION_AVAILABLE, INITIATED, …
}

var qnbOrderID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

// Status reads the gateway order (Retrieve Order). No order yet: the buyer
// hasn't paid.
func (g *QNB) Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error) {
	if !qnbOrderID.MatchString(ref) {
		return StatusResult{}, &GatewayError{Provider: ProviderQNB, Code: "bad_reference", Message: "Not a QNB order id."}
	}
	var res struct {
		ID                  string      `json:"id"`
		Result              string      `json:"result"`
		Status              string      `json:"status"`
		Amount              json.Number `json:"amount"`
		TotalCapturedAmount json.Number `json:"totalCapturedAmount"`
		Currency            string      `json:"currency"`
		Reference           string      `json:"reference"`
	}
	err := g.call(ctx, c, http.MethodGet, "/order/"+url.PathEscape(ref), nil, &res)
	if errors.Is(err, errQNBNoOrder) {
		return StatusResult{State: "pending", Ref: ref, AttemptID: ref, Raw: map[string]any{"status": "NOT_FOUND"}}, nil
	}
	if err != nil {
		return StatusResult{}, err
	}
	amount := res.Amount.String()
	if st := qnbState(res.Status, res.Result); st == "paid" && res.TotalCapturedAmount.String() != "" {
		amount = res.TotalCapturedAmount.String()
	}
	return StatusResult{State: qnbState(res.Status, res.Result), Ref: cmpOr(res.ID, ref), AttemptID: cmpOr(res.Reference, ref), Amount: amount, Currency: res.Currency,
		Raw: map[string]any{"id": res.ID, "status": res.Status, "result": res.Result, "amount": res.Amount.String(),
			"captured": res.TotalCapturedAmount.String(), "currency": res.Currency}}, nil
}

// TestConnection looks up an order that doesn't exist: good credentials get
// "not found", bad ones 401.
func (g *QNB) TestConnection(ctx context.Context, c Creds, test bool) error {
	if _, err := g.qnbHost(c["gateway_url"]); err != nil {
		return err
	}
	_, err := g.Status(ctx, c, test, "sooquna-connection-test")
	if probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderQNB, Code: ge.Code, Message: "QNB rejected the merchant ID or API password."}
		}
		return err
	}
	return nil
}
