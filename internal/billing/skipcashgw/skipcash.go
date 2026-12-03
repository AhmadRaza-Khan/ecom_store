// Package skipcashgw collects Sooquna's subscriptions with SkipCash
// recurring payments (specs 29 §3), through Sooquna's own SkipCash account.
package skipcashgw

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/payments"
)

// Config is Sooquna's own SkipCash merchant account (not a store's).
type Config struct {
	ClientID, KeyID, KeySecret, WebhookKey string
	Sandbox                                bool
}

func (c Config) Configured() bool {
	return c.ClientID != "" && c.KeyID != "" && c.KeySecret != ""
}

type skipCashGateway struct {
	cfg Config
	sc  *payments.SkipCash
}

// NewSkipCash returns the SkipCash billing gateway (nil when not configured).
func New(cfg Config) billing.Gateway {
	if !cfg.Configured() {
		return nil
	}
	return &skipCashGateway{cfg: cfg, sc: payments.NewSkipCash()}
}

func (g *skipCashGateway) Name() string { return "skipcash" }
func (g *skipCashGateway) Live() bool   { return !g.cfg.Sandbox }

func (g *skipCashGateway) creds() payments.Creds {
	return payments.Creds{"client_id": g.cfg.ClientID, "key_id": g.cfg.KeyID, "key_secret": g.cfg.KeySecret, "webhook_key": g.cfg.WebhookKey}
}

// doha: SkipCash schedules by calendar date in Qatar.
var doha = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Qatar"); err == nil {
		return l
	}
	return time.FixedZone("AST", 3*3600)
}()

func (g *skipCashGateway) StartRecurring(ctx context.Context, r billing.RecurringRequest) (string, string, error) {
	p := payments.SkipCashPayment{Amount: billing.MinorToDecimal(r.AmountMinor), FirstName: r.Customer.FirstName, LastName: r.Customer.LastName,
		Phone: r.Customer.Phone, Email: r.Customer.Email, Street: r.Customer.Street, City: r.Customer.City, Country: r.Customer.Country}
	return g.sc.CreateRecurring(ctx, g.creds(), g.cfg.Sandbox, p, payments.Recurring{
		PlanName: r.PlanName, Interval: r.Interval, Frequency: 1, AllowedFailed: r.MaxFailures,
		StartDate: r.StartDate.In(doha).Format(time.DateOnly), EndDate: r.EndDate.In(doha).Format(time.DateOnly),
		FirstAmount: billing.MinorToDecimal(r.FirstMinor), WebhookURL: r.WebhookURL, ReturnURL: r.ReturnURL,
		Subject: r.PlanName, Description: r.Description, TransactionRef: r.Reference,
	})
}

func (g *skipCashGateway) StartPayment(ctx context.Context, r billing.PaymentRequest) (string, string, error) {
	return g.sc.CreatePayment(ctx, g.creds(), g.cfg.Sandbox, payments.SkipCashPayment{Amount: billing.MinorToDecimal(r.AmountMinor),
		FirstName: r.Customer.FirstName, LastName: r.Customer.LastName, Phone: r.Customer.Phone, Email: r.Customer.Email,
		Street: r.Customer.Street, City: r.Customer.City, Country: r.Customer.Country, TransactionID: r.Reference}, r.ReturnURL)
}

func (g *skipCashGateway) Payment(ctx context.Context, ref string) (billing.GatewayPayment, error) {
	d, err := g.sc.Details(ctx, g.creds(), g.cfg.Sandbox, ref)
	if err != nil {
		return billing.GatewayPayment{}, err
	}
	amount, _ := billing.DecimalToMinor(d.Amount)
	return billing.GatewayPayment{Ref: d.Ref, State: d.State, AmountMinor: amount, Reference: d.AttemptID, RecurringRef: d.RecurringSubscriptionID,
		CardBrand: billing.CardBrand(d.CardType, d.CardNumber), CardLast4: billing.Last4(d.CardNumber),
		Raw: map[string]any{"status_id": d.StatusID, "amount": d.Amount, "transaction_id": d.AttemptID, "recurring_subscription_id": d.RecurringSubscriptionID}}, nil
}

func (g *skipCashGateway) CancelRecurring(ctx context.Context, ref string) error {
	return g.sc.CancelRecurring(ctx, g.creds(), g.cfg.Sandbox, ref)
}

func (g *skipCashGateway) UpdateCard(ctx context.Context, ref string, c billing.Customer) (string, error) {
	return g.sc.UpdateCard(ctx, g.creds(), g.cfg.Sandbox, ref, payments.SkipCashPayment{FirstName: c.FirstName, LastName: c.LastName, Phone: c.Phone, Email: c.Email})
}

func (g *skipCashGateway) ParseWebhook(h http.Header, body []byte) (billing.WebhookEvent, error) {
	ev, ok, err := payments.ParseRecurringWebhook(g.cfg.WebhookKey, h.Get("Authorization"), body)
	if err != nil {
		return billing.WebhookEvent{}, err
	}
	status, _ := strconv.Atoi(ev.StatusID.String())
	return billing.WebhookEvent{PaymentRef: ev.PaymentID, StatusID: status, RecurringRef: ev.RecurringSubscriptionID, SignatureOK: ok}, nil
}

// Factory builds the gateway from credentials saved in the ops console.
func Factory(c billing.GatewayCreds, sandbox bool) billing.Gateway {
	return New(Config{ClientID: c.ClientID, KeyID: c.KeyID, KeySecret: c.KeySecret, WebhookKey: c.WebhookKey, Sandbox: sandbox})
}

// TestPayment opens a one-off 1.00 QAR payment (not recurring): the ops
// console's check that the credentials work.
func (g *skipCashGateway) TestPayment(ctx context.Context, returnURL string) (string, string, error) {
	return g.sc.CreatePayment(ctx, g.creds(), g.cfg.Sandbox, payments.SkipCashPayment{Amount: "1.00", FirstName: "Sooquna", LastName: "Ops",
		Phone: "+97400000000", Email: "ops-test@sooquna.com", Country: "QA", City: "Doha", Street: "Test", TransactionID: "ops-test-" + time.Now().UTC().Format("20060102150405")}, returnURL)
}
