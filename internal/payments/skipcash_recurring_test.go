package payments

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A recording SkipCash: what each call sent, and a canned answer per path.
func recordingSkipCash(t *testing.T, answers map[string]string) (*SkipCash, map[string]map[string]any, map[string]string) {
	bodies, auths := map[string]map[string]any{}, map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		bodies[r.URL.Path], auths[r.URL.Path] = b, r.Header.Get("Authorization")
		_, _ = w.Write([]byte(answers[r.URL.Path]))
	}))
	t.Cleanup(srv.Close)
	return &SkipCash{HTTP: srv.Client(), SandboxURL: srv.URL, LiveURL: srv.URL}, bodies, auths
}

var creds = Creds{"client_id": "client-1", "key_id": "key-1", "key_secret": "secret-xyz", "webhook_key": "hook-key"}

// The recurring fields ride along unsigned; the signature covers the
// standard payment fields only (dev.skipcash.app/doc/authentication).
func TestSkipCashCreateRecurring(t *testing.T) {
	g, bodies, auths := recordingSkipCash(t, map[string]string{
		"/api/v1/payments": `{"resultObj":{"id":"f0f18db8-ae45-4be2-a155-9f7f0714874b","payUrl":"https://pay.example/x"},"hasError":false}`})
	ref, url, err := g.CreateRecurring(t.Context(), creds, true, SkipCashPayment{Amount: "170.00", FirstName: "Noor", LastName: "Hassan",
		Phone: "+97455551234", Email: "noor@example.com", Country: "QA", City: "Doha"},
		Recurring{PlanName: "Sooquna Grow (shop)", Interval: "month", Frequency: 1, StartDate: "2026-12-01", EndDate: "2036-11-01",
			AllowedFailed: 3, FirstAmount: "85.00", WebhookURL: "https://api.sooquna.com/hooks/billing/skipcash",
			ReturnURL: "https://admin.sooquna.com/store/shop/settings/subscription?checkout=x", TransactionRef: "0193a1b2-c3d4-7e5f-8a6b-000000000001"})
	require.NoError(t, err)
	assert.Equal(t, "f0f18db8-ae45-4be2-a155-9f7f0714874b", ref)
	assert.Equal(t, "https://pay.example/x", url)
	b := bodies["/api/v1/payments"]
	assert.Equal(t, true, b["isRecurring"])
	assert.Equal(t, "month", b["interval"])
	assert.Equal(t, "1", b["frequency"])
	assert.Equal(t, "2026-12-01", b["startDate"])
	assert.Equal(t, "3", b["allowedFailedAttempts"])
	assert.Equal(t, "85.00", b["firstPaymentAmount"])
	assert.Equal(t, "170.00", b["amount"])
	assert.Equal(t, "https://api.sooquna.com/hooks/billing/skipcash", b["webhookUrl"])
	// SkipCash's field order, empty fields left out (the recurring ones aren't signed).
	var fields [][2]string
	for _, k := range []string{"uid", "keyId", "amount", "firstName", "lastName", "phone", "email", "street", "city", "state", "country", "postalCode", "transactionId"} {
		v, _ := b[k].(string)
		fields = append(fields, [2]string{strings.ToUpper(k[:1]) + k[1:], v})
	}
	want := signature("secret-xyz", fields)
	assert.Equal(t, want, auths["/api/v1/payments"], "signed like any payment")

	// The same amount for the first payment isn't sent as a separate one.
	_, _, err = g.CreateRecurring(t.Context(), creds, true, SkipCashPayment{Amount: "170.00", FirstName: "N", LastName: "H", Phone: "1", Email: "a@b.c"},
		Recurring{Interval: "month", FirstAmount: "170.00"})
	require.NoError(t, err)
	assert.NotContains(t, bodies["/api/v1/payments"], "firstPaymentAmount")
}

func TestSkipCashRecurringCalls(t *testing.T) {
	id := "f0f18db8-ae45-4be2-a155-9f7f0714874b"
	g, bodies, auths := recordingSkipCash(t, map[string]string{
		"/api/v1/payments/" + id:               `{"resultObj":{"id":"` + id + `","statusId":2,"amount":"170.00","transactionId":"t-1","recurringSubscriptionId":"7c9e6679-7425-40de-944b-e07fc1f90ae7","cardNumber":"4111********1111","cardType":"Credit Card"},"hasError":false}`,
		"/api/v1/payments/subscription/cancel": `{"resultObj":{"subscriptionId":"7c9e","isCancelled":true,"message":"Subscription cancel"},"returnCode":200,"hasError":false}`,
		"/api/v1/payments/update-card":         `{"resultObj":{"payUrl":"https://pay.example/card"},"hasError":false}`,
	})
	d, err := g.Details(t.Context(), creds, true, id)
	require.NoError(t, err)
	assert.Equal(t, "paid", d.State)
	assert.Equal(t, "7c9e6679-7425-40de-944b-e07fc1f90ae7", d.RecurringSubscriptionID)
	assert.Equal(t, "4111********1111", d.CardNumber)
	assert.Equal(t, "client-1", auths["/api/v1/payments/"+id], "status reads use the client id")

	require.NoError(t, g.CancelRecurring(t.Context(), creds, true, "7c9e6679-7425-40de-944b-e07fc1f90ae7"))
	assert.Equal(t, "7c9e6679-7425-40de-944b-e07fc1f90ae7", bodies["/api/v1/payments/subscription/cancel"]["Id"])
	assert.Equal(t, signature("secret-xyz", [][2]string{{"Id", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}, {"KeyId", "key-1"}}),
		auths["/api/v1/payments/subscription/cancel"])

	url, err := g.UpdateCard(t.Context(), creds, true, "7c9e6679-7425-40de-944b-e07fc1f90ae7", SkipCashPayment{FirstName: "Noor", LastName: "Hassan", Phone: "+97455551234", Email: "n@e.com"})
	require.NoError(t, err)
	assert.Equal(t, "https://pay.example/card", url)
	assert.Equal(t, signature("secret-xyz", [][2]string{{"KeyId", "key-1"}, {"RecurringSubscriptionId", "7c9e6679-7425-40de-944b-e07fc1f90ae7"}}),
		auths["/api/v1/payments/update-card"])
}

func TestSkipCashRecurringWebhook(t *testing.T) {
	body := []byte(`{"PaymentId":"f0f18db8-ae45-4be2-a155-9f7f0714874b","Amount":"170.00","StatusId":2,"VisaId":"v-1","RecurringSubscriptionId":"7c9e","CardNubmer":"4111********1111"}`)
	sig := signature("hook-key", [][2]string{{"PaymentId", "f0f18db8-ae45-4be2-a155-9f7f0714874b"}, {"Amount", "170.00"}, {"StatusId", "2"}, {"VisaId", "v-1"}})
	ev, ok, err := ParseRecurringWebhook("hook-key", sig, body)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, "7c9e", ev.RecurringSubscriptionID)
	assert.Equal(t, "4111********1111", ev.CardNumber)
	_, ok, _ = ParseRecurringWebhook("hook-key", "forged", body)
	assert.False(t, ok)
}
