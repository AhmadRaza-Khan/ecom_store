package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

// SkipCash recurring payments (https://dev.skipcash.app/doc/recurring-payments/),
// used by platform billing (specs 29) to collect Sooquna's subscriptions.
// The first payment happens on SkipCash's page like any payment; SkipCash
// then charges the same card on its schedule and calls the webhook for each
// charge, carrying the RecurringSubscriptionId. The recurring fields are not
// part of the request signature.

// Recurring describes the schedule SkipCash runs after the first payment.
type Recurring struct {
	PlanName       string // shown to the customer
	Interval       string // day | week | month | year
	Frequency      int    // every N intervals (1: every month)
	StartDate      string // YYYY-MM-DD, the schedule's first charge
	EndDate        string // YYYY-MM-DD
	AllowedFailed  int    // failed charges before SkipCash ends the plan
	FirstAmount    string // the first payment, when it differs from Amount ("" otherwise)
	WebhookURL     string
	ReturnURL      string
	Subject        string
	Description    string
	TransactionRef string // ours, max 40 characters
}

// CreateRecurring starts a recurring payment: the customer pays the first
// charge at payURL.
func (g *SkipCash) CreateRecurring(ctx context.Context, c Creds, test bool, p SkipCashPayment, r Recurring) (ref, payURL string, err error) {
	p.TransactionID = r.TransactionRef
	extra := map[string]any{
		"isRecurring": true, "planName": clip(r.PlanName, 100), "frequency": itoa(max(r.Frequency, 1)), "interval": r.Interval,
		"startDate": r.StartDate, "endDate": r.EndDate, "allowedFailedAttempts": itoa(r.AllowedFailed),
	}
	if r.FirstAmount != "" && r.FirstAmount != p.Amount {
		extra["firstPaymentAmount"] = r.FirstAmount
	}
	for k, v := range map[string]string{"webhookUrl": r.WebhookURL, "returnUrl": r.ReturnURL, "subject": r.Subject, "description": r.Description} {
		if v != "" {
			extra[k] = v
		}
	}
	return g.createWith(ctx, c, test, p, extra)
}

// PaymentDetails is a payment as SkipCash reports it, with what billing
// needs beyond its state: the recurring subscription and the card.
type PaymentDetails struct {
	StatusResult
	StatusID                int
	RecurringSubscriptionID string
	TokenID                 string
	CardType                string // "Credit Card", "Debit Card", "Apple Pay"…
	CardNumber              string // masked, e.g. "4111********1111"
}

// Details asks SkipCash for a payment (authenticated with the client id).
func (g *SkipCash) Details(ctx context.Context, c Creds, test bool, ref string) (PaymentDetails, error) {
	if _, err := uuid.Parse(ref); err != nil {
		return PaymentDetails{}, &GatewayError{Provider: ProviderSkipCash, Code: "bad_reference", Message: "Not a SkipCash payment id."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.base(test)+"/api/v1/payments/"+url.PathEscape(ref), nil) //nolint:gosec // configured host, validated id
	if err != nil {
		return PaymentDetails{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c["client_id"])
	var res struct {
		ID                      string      `json:"id"`
		StatusID                int         `json:"statusId"`
		Amount                  json.Number `json:"amount"`
		TransactionID           string      `json:"transactionId"`
		VisaID                  string      `json:"visaId"`
		RecurringSubscriptionID string      `json:"recurringSubscriptionId"`
		TokenID                 string      `json:"tokenId"`
		CardType                string      `json:"cardType"`
		CardNumber              string      `json:"cardNumber"`
	}
	if err := g.do(req, &res); err != nil {
		return PaymentDetails{}, err
	}
	out := PaymentDetails{StatusID: res.StatusID, TokenID: res.TokenID, CardType: res.CardType, CardNumber: res.CardNumber,
		StatusResult: StatusResult{Ref: res.ID, AttemptID: res.TransactionID, Amount: res.Amount.String(), Currency: "QAR"}}
	if sub := res.RecurringSubscriptionID; sub != "" && strings.Trim(sub, "0-") != "" {
		out.RecurringSubscriptionID = sub // an all-zero id means none
	}
	switch res.StatusID {
	case skipCashPaid:
		out.State = "paid"
	case skipCashCancelled:
		out.State = "cancelled"
	case skipCashFailed, skipCashRejected:
		out.State = "failed"
	default: // new, pending, refunds and anything newer
		out.State = "pending"
	}
	return out, nil
}

// CancelRecurring stops a recurring subscription: no further charges.
func (g *SkipCash) CancelRecurring(ctx context.Context, c Creds, test bool, subscriptionID string) error {
	auth := signature(c["key_secret"], [][2]string{{"Id", subscriptionID}, {"KeyId", c["key_id"]}})
	body, _ := json.Marshal(map[string]string{"Id": subscriptionID, "KeyId": c["key_id"]})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base(test)+"/api/v1/payments/subscription/cancel", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	var res struct {
		IsCancelled bool   `json:"isCancelled"`
		Message     string `json:"message"`
	}
	if err := g.do(req, &res); err != nil {
		return err
	}
	if !res.IsCancelled {
		return &GatewayError{Provider: ProviderSkipCash, Code: "not_cancelled", Message: cmpOr(res.Message, "SkipCash didn't cancel the subscription.")}
	}
	return nil
}

// UpdateCard moves a recurring subscription to a new card: the customer
// pays a small verification charge (5 QAR) at payURL with the new card, and
// the remaining charges use it.
func (g *SkipCash) UpdateCard(ctx context.Context, c Creds, test bool, subscriptionID string, p SkipCashPayment) (payURL string, err error) {
	uid := uuid.NewString()
	auth := signature(c["key_secret"], [][2]string{{"KeyId", c["key_id"]}, {"RecurringSubscriptionId", subscriptionID}})
	body, _ := json.Marshal(map[string]string{"Uid": uid, "KeyId": c["key_id"], "FirstName": clip(p.FirstName, 60), "LastName": clip(p.LastName, 60),
		"Phone": clip(p.Phone, 15), "Email": clip(p.Email, 255), "RecurringSubscriptionId": subscriptionID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.base(test)+"/api/v1/payments/update-card", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", auth)
	var res struct {
		PayURL string `json:"payUrl"`
	}
	if err := g.do(req, &res); err != nil {
		return "", err
	}
	if res.PayURL == "" {
		return "", &GatewayError{Provider: ProviderSkipCash, Code: "no_pay_url", Message: "SkipCash didn't return a page to enter the new card."}
	}
	return res.PayURL, nil
}

// RecurringWebhook is a SkipCash webhook with the recurring and card fields.
type RecurringWebhook struct {
	SkipCashWebhook
	RecurringSubscriptionID string `json:"RecurringSubscriptionId"`
	TokenID                 string `json:"TokenId"`
	CardType                string `json:"CardType"`
	CardNumber              string `json:"CardNubmer"` // sic: SkipCash's spelling
}

// ParseRecurringWebhook reads a webhook body and checks its signature with
// the webhook key. The payment is still re-checked with Details before
// anything is trusted.
func ParseRecurringWebhook(webhookKey, authHeader string, body []byte) (RecurringWebhook, bool, error) {
	var ev RecurringWebhook
	if err := json.Unmarshal(body, &ev); err != nil || ev.PaymentID == "" {
		return ev, false, &GatewayError{Provider: ProviderSkipCash, Code: "bad_webhook", Message: "Not a SkipCash webhook."}
	}
	return ev, ev.Verify(webhookKey, authHeader), nil
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// CreatePayment starts a one-off payment (billing's credential test).
func (g *SkipCash) CreatePayment(ctx context.Context, c Creds, test bool, p SkipCashPayment, returnURL string) (ref, payURL string, err error) {
	var extra map[string]any
	if returnURL != "" {
		extra = map[string]any{"returnUrl": returnURL}
	}
	return g.createWith(ctx, c, test, p, extra)
}
