package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/money"
)

// Gateway is one payment provider (specs 12 §2). Every one of them takes
// the card (or the pay-later application) on its own hosted page, so card
// data never reaches us (PCI SAQ A, §1). A payment is created, the buyer is
// sent to the provider, and it is confirmed by asking the provider for its
// status — never by trusting the return URL or a webhook's body alone.
type Gateway interface {
	Info() GatewayInfo
	// Check validates the credentials' shape before they are saved.
	Check(c Creds, test bool) error
	Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error)
	Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error)
	TestConnection(ctx context.Context, c Creds, test bool) error
}

// returner reads the buyer's return: the provider's reference (to look up
// with Status), or a signed result when the provider has no status API.
type returner interface {
	ReturnRef(r *http.Request, c func() (Creds, bool)) (ref string, verified *StatusResult)
}

// webhooker parses and verifies an inbound webhook.
type webhooker interface {
	Webhook(c Creds, h http.Header, body []byte) (Webhook, error)
}

// settler finishes a payment the provider approved but holds (pay-later
// providers): Tabby captures it, Tamara authorises it.
type settler interface {
	Settle(ctx context.Context, c Creds, test bool, ref string, st StatusResult) (StatusResult, error)
}

// Webhook is what an inbound notification says.
type Webhook struct {
	Ref      string        // the provider's payment reference
	EventID  string        // unique per delivery (duplicates are ignored)
	SigOK    bool          // the signature matched the merchant's secret
	Verified *StatusResult // a signed final result (providers without a status API)
}

// Creds are a merchant's credentials for one provider (stored encrypted).
// The service adds the store's currency under storeCurrency.
type Creds map[string]string

const storeCurrency = "_currency"

// Field is one credential the merchant enters.
type Field struct {
	Key      string   `json:"key"`
	Secret   bool     `json:"secret"`   // masked after saving; a password input
	Required bool     `json:"required"` // needed to turn the provider on
	Options  []string `json:"options,omitempty"`
}

// GatewayInfo is what Settings > Payments shows about a provider.
type GatewayInfo struct {
	Provider   string   `json:"provider"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"` // cards | pay_later
	Countries  []string `json:"countries"`
	Currencies []string `json:"currencies"`
	Methods    []string `json:"methods"` // card brands and wallets, for the icons
	// Order limits in minor units of the first currency (0: none).
	MinAmount int64   `json:"min_amount,omitempty"`
	MaxAmount int64   `json:"max_amount,omitempty"`
	Fields    []Field `json:"fields"`
	Webhook   bool    `json:"webhook"`    // the merchant pastes our webhook URL in the provider's portal
	ReturnURL bool    `json:"return_url"` // likewise the return URL (others get it with each payment)
	SignupURL string  `json:"signup_url"`
	DocsURL   string  `json:"docs_url"`
	// The checkout's payment option.
	Title       string `json:"-"`
	Description string `json:"-"`
}

// Payment is what the buyer pays and who they are.
type Payment struct {
	AttemptID  string // ours; providers echo it back
	Amount     int64  // minor units
	Currency   string
	FirstName  string
	LastName   string
	Email      string
	Phone      string
	Street     string
	City       string
	State      string
	Country    string
	Zip        string
	Lang       string // en | ar
	StoreName  string
	ReturnURL  string // the buyer comes back here (success, failure or cancel)
	CancelURL  string
	WebhookURL string
	Lines      []PaymentLine
	// CardToken: pay with the buyer's saved card (CardRepayer gateways).
	CardToken string
	Shipping  int64
	Tax       int64
	Discount  int64
	ShipTo    *Address
}

type PaymentLine struct {
	Title     string
	SKU       string
	Quantity  int64
	UnitPrice int64
	Total     int64
}

type Address struct {
	FirstName, LastName, Phone string
	Street, City, Region       string
	Country, Zip               string
}

// Session is how the buyer gets to the provider: a URL to go to, or a form
// to post (Sadad's checkout is a signed form).
type Session struct {
	Ref         string
	RedirectURL string
	Form        *PostForm
}

type PostForm struct {
	Action string            `json:"action"`
	Fields map[string]string `json:"fields"`
}

// StatusResult is a payment's state at the provider.
type StatusResult struct {
	State     string // paid | authorized | pending | failed | cancelled
	Ref       string // the provider's reference, when the lookup used another key
	AttemptID string // ours, echoed by the provider
	Amount    string // decimal, in Currency
	Currency  string
	Raw       map[string]any // redacted, for the ledger
	// CardToken: the buyer saved their card at the provider; a later
	// payment can use it (CardRepayer).
	CardToken string
}

// CardRepayer: the provider takes a saved card on a new payment (the buyer
// still confirms on its page, usually with a bank code): SkipCash.
type CardRepayer interface {
	RepaysSavedCards() bool
}

// GatewayError is a failure reported by the provider (shown to the merchant
// in the attempt, to the buyer as a generic message).
type GatewayError struct {
	Provider string
	Code     string
	Message  string
}

func (e *GatewayError) Error() string { return e.Provider + ": " + e.Message }

type netError struct {
	provider string
	err      error
}

func (e *netError) Error() string { return e.provider + " unreachable: " + e.err.Error() }

// probeErr keeps only the errors that mean the credentials or the
// connection are wrong; anything else is the provider answering normally.
func probeErr(err error) error {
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

// decimal formats minor units for a provider ("115.00", "12.500").
func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return fmt.Sprintf("%d", amount)
	}
	return m.Decimal()
}

// sameAmount: the provider's decimal amount is what we asked for.
// Providers may pad decimals (SkipCash reports "19.000" for QAR 19): zeros
// past the currency's precision don't change the amount.
func sameAmount(dec, currency string, want int64) bool {
	dec = strings.TrimSpace(dec)
	if exp, err := money.Currency(currency).Exponent(); err == nil {
		if i := strings.IndexByte(dec, '.'); i >= 0 {
			for len(dec)-i-1 > exp && strings.HasSuffix(dec, "0") {
				dec = dec[:len(dec)-1]
			}
			dec = strings.TrimSuffix(dec, ".")
		}
	}
	m, err := money.Parse(dec, currency)
	return err == nil && m.Amount == want
}

// httpJSON is the JSON round trip most providers use: errors on 401/403 are
// "unauthorized", other failures carry what the provider said.
type httpJSON struct {
	provider string
	client   *http.Client
}

func (h httpJSON) do(ctx context.Context, method, url string, headers map[string]string, body, into any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd) //nolint:gosec // the provider's configured host (sandbox or live), never user input
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req) //nolint:gosec // requests only go to the provider's configured host
	if err != nil {
		return &netError{h.provider, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &GatewayError{Provider: h.provider, Code: "unauthorized", Message: "The credentials were rejected."}
	}
	if resp.StatusCode >= 300 {
		return &GatewayError{Provider: h.provider, Code: "gateway_error", Message: errorText(raw, resp.StatusCode)}
	}
	if into != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, into); err != nil {
			return &GatewayError{Provider: h.provider, Code: "bad_response", Message: fmt.Sprintf("Unexpected response (HTTP %d).", resp.StatusCode)}
		}
	}
	return nil
}

// errorText pulls a readable message out of a provider's error body.
func errorText(raw []byte, status int) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) == nil {
		for _, k := range []string{"message", "Message", "error", "errorMessage", "description"} {
			if s, ok := v[k].(string); ok && s != "" {
				return s
			}
		}
		for _, k := range []string{"errors", "ValidationErrors"} {
			if list, ok := v[k].([]any); ok && len(list) > 0 {
				if m, ok := list[0].(map[string]any); ok {
					for _, f := range []string{"description", "Error", "message", "error"} {
						if s, ok := m[f].(string); ok && s != "" {
							return s
						}
					}
				}
			}
		}
	}
	return fmt.Sprintf("HTTP %d.", status)
}

// orDash fills a field a provider requires.
func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}
