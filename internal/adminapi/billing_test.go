package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/platform/clock"
	"github.com/sooquna/sooquna/internal/platform/crypto"
)

// fakeBillingGateway stands in for SkipCash: checkouts wait to be paid, recurring
// charges are made by the test.
type fakeBillingGateway struct {
	mu        sync.Mutex
	payments  map[string]billing.GatewayPayment
	starts    []billing.RecurringRequest
	oneOff    []billing.PaymentRequest
	cancelled []string
}

func newFakeBillingGateway() *fakeBillingGateway {
	return &fakeBillingGateway{payments: map[string]billing.GatewayPayment{}}
}

func (g *fakeBillingGateway) Name() string { return "skipcash" }
func (g *fakeBillingGateway) Live() bool   { return false }

func (g *fakeBillingGateway) StartRecurring(_ context.Context, r billing.RecurringRequest) (string, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := uuid.NewString()
	g.starts = append(g.starts, r)
	g.payments[ref] = billing.GatewayPayment{Ref: ref, State: "pending", Reference: r.Reference, AmountMinor: r.FirstMinor}
	return ref, "https://pay.example/" + ref, nil
}

func (g *fakeBillingGateway) StartPayment(_ context.Context, r billing.PaymentRequest) (string, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := uuid.NewString()
	g.oneOff = append(g.oneOff, r)
	g.payments[ref] = billing.GatewayPayment{Ref: ref, State: "pending", Reference: r.Reference, AmountMinor: r.AmountMinor}
	return ref, "https://pay.example/" + ref, nil
}

// payOneOff: the merchant pays the last one-off payment page.
func (g *fakeBillingGateway) payOneOff() (string, billing.PaymentRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	last := g.oneOff[len(g.oneOff)-1]
	for ref, p := range g.payments {
		if p.Reference == last.Reference {
			p.State, p.CardBrand, p.CardLast4 = "paid", "Visa", "4242"
			g.payments[ref] = p
			return ref, last
		}
	}
	panic("no one-off payment")
}

func (g *fakeBillingGateway) Payment(_ context.Context, ref string) (billing.GatewayPayment, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, ok := g.payments[ref]
	if !ok {
		return p, errors.New("unknown payment")
	}
	return p, nil
}

func (g *fakeBillingGateway) CancelRecurring(_ context.Context, ref string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cancelled = append(g.cancelled, ref)
	return nil
}

func (g *fakeBillingGateway) UpdateCard(context.Context, string, billing.Customer) (string, error) {
	return "https://pay.example/card", nil
}

func (g *fakeBillingGateway) ParseWebhook(_ http.Header, body []byte) (billing.WebhookEvent, error) {
	var ev struct {
		PaymentID string `json:"PaymentId"`
	}
	err := json.Unmarshal(body, &ev)
	return billing.WebhookEvent{PaymentRef: ev.PaymentID, SignatureOK: true}, err
}

// payCheckout: the merchant pays the last checkout's page; SkipCash starts
// the recurring subscription rec.
func (g *fakeBillingGateway) payCheckout(rec string) (string, billing.RecurringRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	last := g.starts[len(g.starts)-1]
	for ref, p := range g.payments {
		if p.Reference == last.Reference {
			p.State, p.RecurringRef, p.CardBrand, p.CardLast4 = "paid", rec, "Visa", "4242"
			g.payments[ref] = p
			return ref, last
		}
	}
	panic("no checkout payment")
}

// charge: SkipCash charges the recurring subscription.
func (g *fakeBillingGateway) charge(rec, state string, amount int64) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ref := uuid.NewString()
	g.payments[ref] = billing.GatewayPayment{Ref: ref, State: state, AmountMinor: amount, RecurringRef: rec, CardBrand: "Visa", CardLast4: "4242"}
	return ref
}

// The acceptance run (specs 29 §8): trial -> no plan -> dunning -> frozen ->
// pay -> active -> failed charge -> paid -> upgrade (prorated) -> limits on
// downgrade -> cancel -> closed. Invoices are sequential and immutable;
// partner earnings follow paid invoices and refunds.
func TestBillingLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := e.svc.Billing
	clk := clock.NewFake(time.Now())
	b.SetClock(clk)
	gw := newFakeBillingGateway()
	b.UseGateway(billing.Config{AdminURL: "https://admin.sooquna.test", APIURL: "https://api.sooquna.test", RequirePaymentAfterTrial: true}, gw)
	owner := plain(e.ownerID)
	run := func() { require.NoError(t, b.RunCycle(ctx)) }
	state := func() map[string]any {
		status, out := e.do(owner, http.MethodGet, e.store("/billing/subscription"), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	subStatus := func() string { return state()["subscription"].(map[string]any)["status"].(string) }
	storeStatus := func() (s string) {
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT status::text FROM stores WHERE id = $1`, e.storeID).Scan(&s))
		return s
	}
	events := func(kind string) (n int) {
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM billing_events WHERE store_id = $1 AND kind = $2`, e.storeID, kind).Scan(&n))
		return n
	}

	// A partner referred the store: they earn 20% of paid invoices.
	partner := uuid.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO organizations (id, type, name, referral_code, partner_status) VALUES ($1, 'partner', 'Agency', 'AGENCY1', 'approved')`, partner)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO partner_referrals (id, partner_org_id, store_id, source, share_percent, share_months, started_at, ends_at)
		VALUES ($1, $2, $3, 'link', 20, 24, now() - interval '1 day', now() + interval '2 years')`, uuid.New(), partner, e.storeID)
	require.NoError(t, err)

	// A month's trial of Grow.
	st := state()
	sub := st["subscription"].(map[string]any)
	assert.Equal(t, "trialing", sub["status"])
	assert.InDelta(t, 30, sub["trial_days_left"], 1)
	assert.Equal(t, true, st["online_payment"])

	// The trial ends without a plan: dunning, reminders, frozen on day 14.
	clk.Advance(31 * 24 * time.Hour)
	run()
	assert.Equal(t, "past_due", subStatus())
	assert.NotNil(t, state()["freezes_at"])
	for range 8 {
		clk.Advance(24 * time.Hour)
		run()
	}
	assert.Equal(t, 4, events("reminder_sent"), "days 1, 3, 5 and 7")
	assert.Equal(t, "past_due", subStatus())
	clk.Advance(7 * 24 * time.Hour)
	run()
	assert.Equal(t, "frozen", subStatus())
	assert.Equal(t, "frozen", storeStatus())

	// Frozen: the admin is billing-only.
	status, out := e.do(owner, http.MethodPost, e.store("/locations"), map[string]any{"name": "Warehouse"})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "store_frozen", out["code"])

	// Pay for Grow: the preview, then SkipCash's page.
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription?preview=true"), map[string]any{"plan": "grow"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "subscribe", out["kind"], "never paid: a first subscription")
	assert.Equal(t, float64(17000), out["quote"].(map[string]any)["total_minor"])
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription"), map[string]any{"plan": "grow"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Contains(t, out["pay_url"], "https://pay.example/")
	checkout := out["id"].(string)
	_, req := gw.payCheckout("rec-1")
	assert.Equal(t, int64(17000), req.AmountMinor, "SkipCash charges the plan every month")
	assert.Equal(t, "month", req.Interval)
	assert.Equal(t, clk.Now().Format(time.DateOnly), req.StartDate.Format(time.DateOnly), "starts today: SkipCash takes the first payment at checkout")
	assert.LessOrEqual(t, req.EndDate.Sub(req.StartDate), 3650*24*time.Hour, "SkipCash refuses an end date over 3650 days after the start")
	assert.Equal(t, "https://api.sooquna.test/hooks/billing/skipcash", req.WebhookURL)
	status, out = e.do(owner, http.MethodGet, e.store("/billing/checkouts/"+checkout), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "paid", out["status"], "the return page settles it with SkipCash")
	assert.Equal(t, "active", subStatus())
	assert.Equal(t, "active", storeStatus(), "paying reopens the store")
	st = state()
	assert.Equal(t, "4242", st["card"].(map[string]any)["last4"])
	assert.Equal(t, float64(17000), st["next_charge"].(map[string]any)["amount_minor"])
	var earned int64
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT coalesce(sum(amount_minor), 0) FROM partner_earnings WHERE store_id = $1`, e.storeID).Scan(&earned))
	assert.Equal(t, int64(3400), earned, "20% of 170.00")

	// The next month's charge fails, then goes through.
	var periodEnd time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT current_period_end FROM subscriptions WHERE store_id = $1`, e.storeID).Scan(&periodEnd))
	clk.Set(periodEnd.Add(time.Hour))
	res, err := b.HandlePayment(ctx, gw.charge("rec-1", "failed", 17000))
	require.NoError(t, err)
	assert.Equal(t, "renewal failed", res)
	assert.Equal(t, "past_due", subStatus())
	assert.Equal(t, float64(17000), state()["amount_due_minor"])
	paid := gw.charge("rec-1", "paid", 17000)
	res, err = b.HandlePayment(ctx, paid)
	require.NoError(t, err)
	assert.Equal(t, "renewal paid", res)
	assert.Equal(t, "active", subStatus())
	assert.Equal(t, float64(0), state()["amount_due_minor"])
	res, err = b.HandlePayment(ctx, paid)
	require.NoError(t, err)
	assert.Equal(t, "duplicate", res, "a webhook delivered twice bills once")
	var newEnd time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT current_period_end FROM subscriptions WHERE store_id = $1`, e.storeID).Scan(&newEnd))
	assert.Equal(t, periodEnd.AddDate(0, 1, 0).UTC(), newEnd.UTC())

	// Upgrade halfway through the month: the unused half of Grow is credited.
	clk.Set(periodEnd.Add(newEnd.Sub(periodEnd) / 2))
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription?preview=true"), map[string]any{"plan": "advanced"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	q := out["quote"].(map[string]any)
	assert.Equal(t, "change_plan", out["kind"])
	assert.InDelta(t, 8500, q["proration_minor"], 1)
	assert.InDelta(t, 95000-8500, q["total_minor"], 1)
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription"), map[string]any{"plan": "advanced"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	gw.payCheckout("rec-2")
	status, out = e.do(owner, http.MethodGet, e.store("/billing/checkouts/"+out["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "paid", out["status"])
	assert.Equal(t, "advanced", state()["subscription"].(map[string]any)["plan"].(map[string]any)["key"])
	assert.Contains(t, gw.cancelled, "rec-1", "the old recurring subscription stops")

	// Too many staff for Basic: the downgrade is refused until they're removed.
	for _, m := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		e.addStaff(m, map[string]any{"permissions": []string{"orders.view"}})
	}
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription?preview=true"), map[string]any{"plan": "basic"})
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "plan_limits", out["code"])

	// Invoices: sequential, and fixed once issued.
	status, out = e.do(owner, http.MethodGet, e.store("/billing/invoices"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var numbers []string
	for _, v := range out["data"].([]any) {
		numbers = append(numbers, v.(map[string]any)["number"].(string))
	}
	assert.Equal(t, []string{"SQ-000003", "SQ-000002", "SQ-000001"}, numbers)
	_, err = e.owner.Exec(ctx, `UPDATE platform_invoices SET total_minor = 1, subtotal_minor = 1 WHERE number = 'SQ-000001'`)
	assert.Error(t, err, "an issued invoice can't change")
	status, out = e.do(owner, http.MethodGet, e.store("/billing/invoices/"+out["data"].([]any)[2].(map[string]any)["id"].(string)+"/pdf?format=html"), nil)
	assert.Equal(t, http.StatusOK, status, "%v", out)

	// A full refund of the first invoice reverses the partner's share.
	var first uuid.UUID
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id FROM platform_invoices WHERE number = 'SQ-000001'`).Scan(&first))
	require.NoError(t, b.RecordRefund(ctx, first, 17000, "RF-1", "Goodwill", "ops:test"))
	var reversed int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM partner_earnings WHERE platform_invoice_id = $1 AND status = 'reversed'`, first).Scan(&reversed))
	assert.Equal(t, 1, reversed)

	// Cancel: SkipCash is stopped before the next charge, the store closes at period end.
	status, out = e.do(owner, http.MethodPost, e.store("/billing/subscription/cancel"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["can_resume"])
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT current_period_end FROM subscriptions WHERE store_id = $1`, e.storeID).Scan(&periodEnd))
	clk.Set(periodEnd.Add(-47 * time.Hour))
	run()
	assert.Contains(t, gw.cancelled, "rec-2")
	assert.Equal(t, "active", storeStatus(), "open until the paid period ends")
	clk.Set(periodEnd.Add(time.Hour))
	run()
	assert.Equal(t, "closed", storeStatus())
	assert.Equal(t, 1, events("subscription_ended"))

	// The ops overview adds it all up.
	rev, err := b.Revenue(ctx)
	require.NoError(t, err)
	var collected int64
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT sum(CASE WHEN kind = 'charge' THEN amount_minor ELSE -amount_minor END) FROM platform_payments WHERE invoice_id IS NOT NULL AND status IN ('paid', 'refunded')`).Scan(&collected))
	assert.Equal(t, collected, rev.CollectedAllTime)
	stmt, err := b.StoreStatement(ctx, e.storeID)
	require.NoError(t, err)
	assert.NotEmpty(t, stmt.Ledger)
	assert.NotEmpty(t, stmt.Events)
}

// testableGateway is the fake with the console's test payment.
type testableGateway struct {
	*fakeBillingGateway
	sandbox bool
}

func (g testableGateway) TestPayment(context.Context, string) (string, string, error) {
	return "test-ref", "https://pay.example/test", nil
}

// SkipCash credentials in the ops console: sandbox and production, masked,
// encrypted, and the switch between them.
func TestBillingGatewaySettings(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := e.svc.Billing
	kr, err := crypto.ParseKeyring(crypto.GenerateKeyringSpec("t"))
	require.NoError(t, err)
	var built []billing.GatewayCreds
	var lastSandbox bool
	b.SetGatewaySource(kr, func(c billing.GatewayCreds, sandbox bool) billing.Gateway {
		if c.ClientID == "" || c.KeyID == "" || c.KeySecret == "" {
			return nil
		}
		built, lastSandbox = append(built, c), sandbox
		return testableGateway{newFakeBillingGateway(), sandbox}
	}, billing.GatewayCreds{}, false)

	// Nothing set: no card payments.
	st, err := b.GatewaySettings(ctx)
	require.NoError(t, err)
	assert.Equal(t, "none", st.Active)
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/billing/subscription"), map[string]any{"plan": "grow"})
	assert.Equal(t, http.StatusServiceUnavailable, status, "%v", out)
	assert.Equal(t, "billing_unavailable", out["code"])

	// Production needs production credentials.
	sandbox := &billing.GatewayCreds{ClientID: "sandbox-client-1111", KeyID: "sandbox-key-2222", KeySecret: "sandbox-secret-value", WebhookKey: "sandbox-hook"}
	_, err = b.SaveGatewaySettings(ctx, "live", sandbox, nil, "ops:a@sooquna.com")
	assert.Error(t, err)

	st, err = b.SaveGatewaySettings(ctx, "sandbox", sandbox, nil, "ops:a@sooquna.com")
	require.NoError(t, err)
	assert.Equal(t, "sandbox", st.Active)
	assert.Equal(t, "console", st.Source)
	assert.True(t, st.Sandbox.Complete)
	assert.Equal(t, "••••1111", st.Sandbox.ClientID)
	assert.False(t, st.Live.Complete)
	raw, _ := json.Marshal(st)
	assert.NotContains(t, string(raw), "sandbox-secret-value", "secrets are never shown")
	assert.True(t, lastSandbox)
	var enc []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT sandbox_enc FROM billing_gateway_settings`).Scan(&enc))
	assert.NotContains(t, string(enc), "sandbox-secret-value", "encrypted at rest")

	// Switch to production; blank fields keep what's saved.
	st, err = b.SaveGatewaySettings(ctx, "live", nil, &billing.GatewayCreds{ClientID: "live-client-3333", KeyID: "live-key-4444", KeySecret: "live-secret"}, "ops:a@sooquna.com")
	require.NoError(t, err)
	assert.Equal(t, "live", st.Active)
	assert.False(t, lastSandbox)
	st, err = b.SaveGatewaySettings(ctx, "live", nil, &billing.GatewayCreds{WebhookKey: "live-hook"}, "ops:a@sooquna.com")
	require.NoError(t, err)
	assert.True(t, st.Live.HasKeySecret, "the secret kept")
	assert.True(t, st.Live.HasWebhookKey)
	assert.Equal(t, "live-secret", built[len(built)-1].KeySecret)

	// The test button: a one-off payment page with a mode's credentials.
	res, err := b.TestGateway(ctx, "sandbox", "")
	require.NoError(t, err)
	assert.Equal(t, "https://pay.example/test", res["pay_url"])

	// Webhooks are logged, and a payment SkipCash can't confirm is retried.
	r := chi.NewRouter()
	b.WebhookRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/billing/skipcash", strings.NewReader(`{"PaymentId":"f0f18db8-ae45-4be2-a155-9f7f0714874b"}`)))
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	var logged int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM billing_webhooks WHERE payment_ref = 'f0f18db8-ae45-4be2-a155-9f7f0714874b'`).Scan(&logged))
	assert.Equal(t, 1, logged)
}
