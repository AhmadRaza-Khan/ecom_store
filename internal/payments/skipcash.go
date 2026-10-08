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

// SkipCashCredentials come from the merchant's SkipCash portal.
type SkipCashCredentials struct {
	ClientID   string `json:"client_id"`
	KeyID      string `json:"key_id"`
	KeySecret  string `json:"key_secret"`
	WebhookKey string `json:"webhook_key"`
}

// SkipCash talks to the SkipCash API. BaseURLs are overridable for tests.
type SkipCash struct {
	HTTP       *http.Client
	SandboxURL string
	LiveURL    string
}

func NewSkipCash() *SkipCash {
	return &SkipCash{HTTP: &http.Client{Timeout: 15 * time.Second}, SandboxURL: SkipCashSandboxURL, LiveURL: SkipCashLiveURL}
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

// GatewayError is a failure reported by the gateway (shown to the merchant in
// the attempt, to the buyer as a generic message).
type GatewayError struct {
	Code    string
	Message string
}

func (e *GatewayError) Error() string { return "skipcash: " + e.Message }

// Create starts a payment and returns SkipCash's payment id and pay URL.
func (g *SkipCash) Create(ctx context.Context, c SkipCashCredentials, test bool, p SkipCashPayment) (ref, payURL string, err error) {
	uid := uuid.NewString()
	if p.PostalCode == "" {
		p.PostalCode = "00000" // Qatar has no postal codes; SkipCash requires the field
	}
	auth := signature(c.KeySecret, [][2]string{
		{"Uid", uid}, {"KeyId", c.KeyID}, {"Amount", p.Amount}, {"FirstName", p.FirstName}, {"LastName", p.LastName},
		{"Phone", p.Phone}, {"Email", p.Email}, {"Street", p.Street}, {"City", p.City}, {"State", p.State},
		{"Country", p.Country}, {"PostalCode", p.PostalCode}, {"TransactionId", p.TransactionID},
	})
	body, _ := json.Marshal(map[string]string{
		"uid": uid, "keyId": c.KeyID, "amount": p.Amount, "firstName": p.FirstName, "lastName": p.LastName, "phone": p.Phone,
		"email": p.Email, "street": p.Street, "city": p.City, "state": p.State, "country": p.Country, "postalCode": p.PostalCode,
		"transactionId": p.TransactionID,
	})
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
		return "", "", &GatewayError{Code: "no_pay_url", Message: "SkipCash didn't return a payment page."}
	}
	return res.ID, res.PayURL, nil
}

// StatusResult is a payment's state at SkipCash.
type StatusResult struct {
	State  string // paid | pending | failed | cancelled
	Amount string
	Raw    map[string]any // redacted for the ledger
}

// Status asks SkipCash for a payment's state (authenticated with the client id).
func (g *SkipCash) Status(ctx context.Context, c SkipCashCredentials, test bool, ref string) (StatusResult, error) {
	if _, err := uuid.Parse(ref); err != nil {
		return StatusResult{}, &GatewayError{Code: "bad_reference", Message: "Not a SkipCash payment id."}
	}
	// The host is configuration (sandbox or live), the path a validated id.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base(test)+"/api/v1/payments/"+url.PathEscape(ref), nil) //nolint:gosec // see above
	if err != nil {
		return StatusResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.ClientID)
	var res struct {
		ID            string      `json:"id"`
		StatusID      int         `json:"statusId"`
		Amount        json.Number `json:"amount"`
		TransactionID string      `json:"transactionId"`
		VisaID        string      `json:"visaId"`
	}
	if err := g.do(req, &res); err != nil {
		return StatusResult{}, err
	}
	out := StatusResult{Amount: res.Amount.String(), Raw: map[string]any{"id": res.ID, "status_id": res.StatusID, "amount": res.Amount.String(),
		"transaction_id": res.TransactionID, "visa_id": res.VisaID}}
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

// TestConnection checks the client id against the API: an unknown payment id
// answers "not found" for valid credentials and 401/403 otherwise.
func (g *SkipCash) TestConnection(ctx context.Context, c SkipCashCredentials, test bool) error {
	_, err := g.Status(ctx, c, test, uuid.NewString())
	var ge *GatewayError
	if errors.As(err, &ge) && ge.Code == "unauthorized" {
		return err
	}
	var ne *netError
	if errors.As(err, &ne) {
		return err
	}
	return nil
}

type netError struct{ err error }

func (e *netError) Error() string { return "skipcash unreachable: " + e.err.Error() }

func (g *SkipCash) do(req *http.Request, into any) error {
	resp, err := g.HTTP.Do(req) //nolint:gosec // requests only go to the configured SkipCash host
	if err != nil {
		return &netError{err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &GatewayError{Code: "unauthorized", Message: "SkipCash rejected the credentials."}
	}
	var env skipCashResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		return &GatewayError{Code: "bad_response", Message: fmt.Sprintf("Unexpected response from SkipCash (HTTP %d).", resp.StatusCode)}
	}
	if resp.StatusCode >= 300 || env.HasError {
		msg := env.ErrorMessage
		if msg == "" {
			msg = fmt.Sprintf("SkipCash returned HTTP %d.", resp.StatusCode)
		}
		return &GatewayError{Code: "gateway_error", Message: msg}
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
