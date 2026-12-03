package billing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Gateway collects Sooquna's subscriptions (specs 29 §3). The merchant pays
// the first charge on the gateway's page; the gateway then charges the card
// on its own schedule and tells us about each charge (webhook). Every charge
// is confirmed by asking the gateway (Payment) before it counts.
type Gateway interface {
	Name() string
	StartRecurring(ctx context.Context, r RecurringRequest) (ref, payURL string, err error)
	StartPayment(ctx context.Context, r PaymentRequest) (ref, payURL string, err error) // one-off (purchases)
	Payment(ctx context.Context, ref string) (GatewayPayment, error)
	CancelRecurring(ctx context.Context, recurringRef string) error
	UpdateCard(ctx context.Context, recurringRef string, c Customer) (payURL string, err error)
	ParseWebhook(h http.Header, body []byte) (WebhookEvent, error)
	Live() bool // charging real cards
}

type Customer struct {
	FirstName, LastName, Email, Phone string
	Street, City, Country             string
}

// RecurringRequest: charge FirstMinor on StartDate (today, at checkout),
// then AmountMinor every Interval after it.
type RecurringRequest struct {
	Reference   string // ours (the checkout id): comes back on the payment
	AmountMinor int64
	FirstMinor  int64
	Currency    string
	PlanName    string
	Interval    string // month | year
	StartDate   time.Time
	EndDate     time.Time
	MaxFailures int
	Customer    Customer
	ReturnURL   string
	WebhookURL  string
	Description string
}

// GatewayPayment is one charge as the gateway reports it.
type GatewayPayment struct {
	Ref          string
	State        string // paid | failed | cancelled | pending
	AmountMinor  int64
	Reference    string // ours, when the charge came from a checkout
	RecurringRef string
	CardBrand    string
	CardLast4    string
	Raw          map[string]any
}

type WebhookEvent struct {
	PaymentRef   string
	StatusID     int
	RecurringRef string
	SignatureOK  bool
}

var ErrNoGateway = errors.New("billing: no payment gateway configured")

// ---------- money ----------

// MinorToDecimal: 6500 -> "65.00" (QAR and every billing currency have 2 decimals).
func MinorToDecimal(m int64) string {
	sign := ""
	if m < 0 {
		sign, m = "-", -m
	}
	return fmt.Sprintf("%s%d.%02d", sign, m/100, m%100)
}

// DecimalToMinor: "65", "65.0", "65.00" -> 6500.
func DecimalToMinor(s string) (int64, error) {
	s = strings.TrimSpace(s)
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > 2 {
		if strings.Trim(frac[2:], "0") != "" {
			return 0, fmt.Errorf("billing: %q has more than 2 decimals", s)
		}
		frac = frac[:2]
	}
	for len(frac) < 2 {
		frac += "0"
	}
	return strconv.ParseInt(whole+frac, 10, 64)
}

func Last4(masked string) string {
	var d []rune
	for _, r := range masked {
		if unicode.IsDigit(r) {
			d = append(d, r)
		}
	}
	if len(d) < 4 {
		return ""
	}
	return string(d[len(d)-4:])
}

// CardBrand from SkipCash's card type and the number's first digit.
func CardBrand(cardType, masked string) string {
	switch {
	case strings.Contains(strings.ToLower(cardType), "apple"):
		return "Apple Pay"
	case strings.Contains(strings.ToLower(cardType), "google"):
		return "Google Pay"
	case strings.HasPrefix(masked, "4"):
		return "Visa"
	case strings.HasPrefix(masked, "5"), strings.HasPrefix(masked, "2"):
		return "Mastercard"
	}
	return strings.TrimSpace(cardType)
}
