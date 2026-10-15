package payments

import (
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // PayLater's webhook format: an MD5 digest, then HMAC-SHA256 over it
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PayLater (Qatar): pay in instalments, QAR 300 to 25,000. A single-use
// payment link (web checkout v2) opens PayLater's page; the result is
// looked up by our order id and pushed by signed webhooks. Access tokens
// come from OAuth client credentials (5 minutes).
// Docs: https://docs.paylaterapp.com

const (
	PayLaterSandboxURL = "https://connect.uat.paylaterapp.com"
	PayLaterLiveURL    = "https://connect.paylaterapp.com"
)

type PayLater struct {
	HTTP                *http.Client
	SandboxURL, LiveURL string

	mu     sync.Mutex
	tokens map[string]payLaterToken
}

type payLaterToken struct {
	value   string
	expires time.Time
}

func NewPayLater() *PayLater {
	return &PayLater{HTTP: &http.Client{Timeout: 20 * time.Second}, SandboxURL: PayLaterSandboxURL, LiveURL: PayLaterLiveURL,
		tokens: map[string]payLaterToken{}}
}

func (g *PayLater) api() httpJSON { return httpJSON{provider: ProviderPayLater, client: g.HTTP} }

func (g *PayLater) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderPayLater, Name: "PayLater", Kind: "pay_later", Countries: []string{"QA"}, Currencies: []string{"QAR"},
		Methods: []string{"paylater"}, MinAmount: 30000, MaxAmount: 2500000,
		Fields: []Field{{Key: "client_id", Required: true}, {Key: "client_secret", Secret: true, Required: true},
			{Key: "outlet_id", Required: true}, {Key: "webhook_secret", Secret: true}},
		Webhook: true, SignupURL: "https://paylaterapp.com", DocsURL: "https://docs.paylaterapp.com",
		Title: "Pay later with PayLater", Description: "Split your purchase into interest-free payments. You'll be redirected to PayLater."}
}

func (g *PayLater) Check(c Creds, _ bool) error {
	if v := c["outlet_id"]; v != "" {
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return fieldErr("outlet_id", "invalid", "The outlet ID is a number, sent by your PayLater account manager.")
		}
	}
	return nil
}

func (g *PayLater) base(test bool) string {
	if test {
		return g.SandboxURL
	}
	return g.LiveURL
}

// token returns a cached access token, fetching a new one shortly before
// the old one expires.
func (g *PayLater) token(ctx context.Context, c Creds, test bool) (string, error) {
	key := fmt.Sprintf("%t|%s|%x", test, c["client_id"], sha256.Sum256([]byte(c["client_secret"])))
	g.mu.Lock()
	if t, ok := g.tokens[key]; ok && time.Now().Before(t.expires) {
		g.mu.Unlock()
		return t.value, nil
	}
	g.mu.Unlock()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {c["client_id"]}, "client_secret": {c["client_secret"]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base(test)+"/auth/realms/api/protocol/openid-connect/token", //nolint:gosec // the configured PayLater host
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.HTTP.Do(req) //nolint:gosec // as above
	if err != nil {
		return "", &netError{ProviderPayLater, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", &GatewayError{Provider: ProviderPayLater, Code: "unauthorized", Message: "PayLater rejected the client ID or client secret."}
	}
	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if resp.StatusCode >= 300 || json.Unmarshal(raw, &res) != nil || res.AccessToken == "" {
		return "", &GatewayError{Provider: ProviderPayLater, Code: "gateway_error", Message: errorText(raw, resp.StatusCode)}
	}
	life := time.Duration(max(res.ExpiresIn-30, 10)) * time.Second
	g.mu.Lock()
	g.tokens[key] = payLaterToken{value: res.AccessToken, expires: time.Now().Add(life)}
	g.mu.Unlock()
	return res.AccessToken, nil
}

func (g *PayLater) call(ctx context.Context, c Creds, test bool, method, path string, body, into any) error {
	tok, err := g.token(ctx, c, test)
	if err != nil {
		return err
	}
	return g.api().do(ctx, method, g.base(test)+path, map[string]string{"Authorization": "Bearer " + tok}, body, into)
}

func (g *PayLater) Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error) {
	outlet, err := strconv.ParseInt(c["outlet_id"], 10, 64)
	if err != nil {
		return Session{}, &GatewayError{Provider: ProviderPayLater, Code: "bad_outlet", Message: "The outlet ID isn't a number."}
	}
	body := map[string]any{"outlet_id": outlet, "currency": p.Currency, "amount": json.Number(decimal(p.Amount, p.Currency)),
		"order_id": p.AttemptID, "success_redirect_url": p.ReturnURL, "fail_redirect_url": p.CancelURL, "expiry_duration": 60}
	var res struct {
		PaymentLinkURL string `json:"paymentLinkUrl"`
	}
	if err := g.call(ctx, c, test, http.MethodPost, "/api/paylater/merchant-portal/v2/web-checkout", body, &res); err != nil {
		return Session{}, err
	}
	if res.PaymentLinkURL == "" {
		return Session{}, &GatewayError{Provider: ProviderPayLater, Code: "no_pay_url", Message: "PayLater didn't return a payment link."}
	}
	return Session{Ref: p.AttemptID, RedirectURL: res.PaymentLinkURL}, nil
}

// Status looks a payment up by our order id (the attempt). PayLater
// doesn't report the amount: the link was made server-side for it.
func (g *PayLater) Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error) {
	if ref == "" || len(ref) > 64 {
		return StatusResult{}, &GatewayError{Provider: ProviderPayLater, Code: "bad_reference", Message: "Not a PayLater order id."}
	}
	var res struct {
		Status            json.Number `json:"status"`
		Message           string      `json:"message"`
		PayLaterOrderID   string      `json:"payLaterOrderId"`
		MerchantReference string      `json:"merchantReference"`
	}
	if err := g.call(ctx, c, test, http.MethodGet, "/api/paylater/merchant-portal/v2/web-checkout/status?order_id="+url.QueryEscape(ref), nil, &res); err != nil {
		return StatusResult{}, err
	}
	out := StatusResult{State: "pending", Ref: ref, AttemptID: cmpOr(res.MerchantReference, ref),
		Raw: map[string]any{"paylater_order_id": res.PayLaterOrderID, "status": res.Status.String(), "message": res.Message}}
	switch res.Status.String() {
	case "2":
		out.State = "paid"
	case "3":
		out.State = "failed"
	}
	return out, nil
}

// TestConnection gets an access token with the client ID and secret.
func (g *PayLater) TestConnection(ctx context.Context, c Creds, test bool) error {
	if _, err := strconv.ParseInt(c["outlet_id"], 10, 64); err != nil {
		return fieldErr("outlet_id", "invalid", "The outlet ID is a number, sent by your PayLater account manager.")
	}
	_, err := g.token(ctx, c, test)
	return err
}

// Webhook: txHash is MD5 (hex) of merchantId+orderId+status+timestamp+
// comments in upper case; signature is HMAC-SHA256 (hex) of txHash with
// the webhook secret.
func (g *PayLater) Webhook(c Creds, _ http.Header, body []byte) (Webhook, error) {
	var ev struct {
		MerchantID json.Number `json:"merchantId"`
		OrderID    string      `json:"orderId"`
		PayLater   string      `json:"paylaterRef"`
		Status     string      `json:"status"`
		Timestamp  json.Number `json:"timestamp"`
		Signature  string      `json:"signature"`
		TxHash     string      `json:"txHash"`
		Comments   string      `json:"comments"`
	}
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.UseNumber()
	if err := d.Decode(&ev); err != nil || ev.OrderID == "" {
		return Webhook{}, errors.New("not a PayLater webhook")
	}
	sum := md5.Sum([]byte(strings.ToUpper(ev.MerchantID.String() + ev.OrderID + ev.Status + ev.Timestamp.String() + ev.Comments))) //nolint:gosec // PayLater's format
	tx := hex.EncodeToString(sum[:])
	m := hmac.New(sha256.New, []byte(c["webhook_secret"]))
	m.Write([]byte(tx))
	sig := hex.EncodeToString(m.Sum(nil))
	ok := c["webhook_secret"] != "" && strings.EqualFold(tx, ev.TxHash) && hmac.Equal([]byte(sig), []byte(strings.ToLower(ev.Signature)))
	return Webhook{Ref: ev.OrderID, EventID: ev.OrderID + ":" + ev.Status + ":" + ev.Timestamp.String(), SigOK: ok}, nil
}
