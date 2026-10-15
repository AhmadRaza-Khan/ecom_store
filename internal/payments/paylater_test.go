package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func payLaterPayment() Payment {
	return Payment{AttemptID: "0190a7e4-0000-7000-8000-000000000001", Amount: 23000, Currency: "AED", FirstName: "Noor", LastName: "Hassan",
		Email: "noor@example.com", Phone: "+971500000001", City: "Dubai", Street: "Al Wasl Rd", Lang: "ar", StoreName: "Sahil",
		ReturnURL: "https://shop.test/payments/x/return?attempt=a", CancelURL: "https://shop.test/payments/x/return?attempt=a&cancel=1",
		WebhookURL: "https://api.test/hooks", Shipping: 1500, Lines: []PaymentLine{{Title: "Linen shirt", SKU: "LS-1", Quantity: 1, UnitPrice: 21500, Total: 21500}}}
}

func TestTabby(t *testing.T) {
	var created map[string]any
	status, captured := "CREATED", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test_tabby" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		pay := map[string]any{"id": "6a1b7d2e-0d3c-4b8e-9b55-7a1c0f0e0001", "status": status, "amount": "230.00", "currency": "AED",
			"order": map[string]any{"reference_id": "0190a7e4-0000-7000-8000-000000000001"}}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/checkout":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&created))
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "created", "payment": pay,
				"configuration": map[string]any{"available_products": map[string]any{"installments": []any{map[string]any{"web_url": "https://checkout.tabby.test/x"}}}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/captures"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			captured, status = body["amount"], "CLOSED"
			pay["status"] = status
			_ = json.NewEncoder(w).Encode(pay)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/payments/"):
			if !strings.HasSuffix(r.URL.Path, "0001") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(pay)
		}
	}))
	defer srv.Close()
	g := NewTabby()
	g.BaseURL = srv.URL
	c := Creds{"secret_key": "sk_test_tabby", "merchant_code": "SAHIL", storeCurrency: "AED"}

	assert.Error(t, g.Check(Creds{"secret_key": "sk_live_x"}, true), "test mode needs a test key")
	sess, err := g.Create(t.Context(), c, true, payLaterPayment())
	require.NoError(t, err)
	assert.Equal(t, "https://checkout.tabby.test/x", sess.RedirectURL)
	p := created["payment"].(map[string]any)
	assert.Equal(t, "230.00", p["amount"])
	assert.Equal(t, "0190a7e4-0000-7000-8000-000000000001", p["order"].(map[string]any)["reference_id"])
	assert.Equal(t, "ar", created["lang"])
	assert.Equal(t, "SAHIL", created["merchant_code"])

	st, err := g.Status(t.Context(), c, true, sess.Ref)
	require.NoError(t, err)
	assert.Equal(t, "pending", st.State)
	status = "AUTHORIZED"
	st, err = g.Status(t.Context(), c, true, sess.Ref)
	require.NoError(t, err)
	assert.Equal(t, "authorized", st.State)
	st, err = g.Settle(t.Context(), c, true, sess.Ref, st)
	require.NoError(t, err)
	assert.Equal(t, "paid", st.State, "captured in full")
	assert.Equal(t, "230.00", captured)

	require.NoError(t, g.TestConnection(t.Context(), c, true))
	c["secret_key"] = "sk_test_wrong"
	assert.Error(t, g.TestConnection(t.Context(), c, true))
}

func jwtHS256(key string, claims map[string]any) string {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	body, _ := json.Marshal(claims)
	payload := enc.EncodeToString(body)
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(head + "." + payload))
	return head + "." + payload + "." + enc.EncodeToString(m.Sum(nil))
}

func TestTamara(t *testing.T) {
	var created map[string]any
	status := "new"
	const order = "5f0d3c1a-7f1e-4e3b-9c2d-000000000002"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tamara-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/checkout":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&created))
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": order, "checkout_id": "c1", "checkout_url": "https://checkout.tamara.test/c1", "status": "new"})
		case r.Method == http.MethodPost && r.URL.Path == "/orders/"+order+"/authorise":
			status = "authorised"
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": order, "status": status})
		case r.Method == http.MethodGet && r.URL.Path == "/orders/"+order:
			_ = json.NewEncoder(w).Encode(map[string]any{"order_id": order, "status": status, "order_reference_id": "0190a7e4-0000-7000-8000-000000000001",
				"total_amount": map[string]any{"amount": 230, "currency": "AED"}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	g := NewTamara()
	g.SandboxURL = srv.URL
	c := Creds{"api_token": "tamara-token", "notification_token": "notify-secret"}

	sess, err := g.Create(t.Context(), c, true, payLaterPayment())
	require.NoError(t, err)
	assert.Equal(t, order, sess.Ref)
	assert.Equal(t, "https://checkout.tamara.test/c1", sess.RedirectURL)
	assert.Equal(t, "AE", created["country_code"])
	assert.Equal(t, "ar_SA", created["locale"])
	assert.Equal(t, "https://api.test/hooks", created["merchant_url"].(map[string]any)["notification"])
	assert.InDelta(t, 230.0, created["total_amount"].(map[string]any)["amount"], 0.001)

	st, err := g.Status(t.Context(), c, true, order)
	require.NoError(t, err)
	assert.Equal(t, "pending", st.State)
	status = "approved"
	st, err = g.Status(t.Context(), c, true, order)
	require.NoError(t, err)
	assert.Equal(t, "authorized", st.State)
	st, err = g.Settle(t.Context(), c, true, order, st)
	require.NoError(t, err)
	assert.Equal(t, "paid", st.State, "authorised: Tamara guarantees it")
	assert.True(t, sameAmount(st.Amount, "AED", 23000))

	// Notifications are signed with the notification token.
	body := []byte(`{"order_id":"` + order + `","event_type":"order_approved"}`)
	h := http.Header{}
	h.Set("Authorization", "Bearer "+jwtHS256("notify-secret", map[string]any{"exp": time.Now().Add(time.Hour).Unix()}))
	ev, err := g.Webhook(c, h, body)
	require.NoError(t, err)
	assert.True(t, ev.SigOK)
	assert.Equal(t, order, ev.Ref)
	h.Set("Authorization", "Bearer "+jwtHS256("someone-else", map[string]any{}))
	ev, _ = g.Webhook(c, h, body)
	assert.False(t, ev.SigOK)
}
