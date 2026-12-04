package adminapi

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/payments"
)

// QNB's Hosted Checkout (the Mastercard Gateway): a session for an order
// keyed by the attempt, the buyer on the gateway's page, the order read back
// on return.
func TestQNBCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)

	const mid, password = "TEST7001234", "pw-qnb"
	var mu sync.Mutex
	var session map[string]any
	status := map[string]string{} // order id → gateway status
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("merchant."+mid+":"+password)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		base := "/api/rest/version/100/merchant/" + mid
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == base+"/session":
			require.NoError(t, json.NewDecoder(r.Body).Decode(&session))
			reply(w, http.StatusCreated, map[string]any{"result": "SUCCESS", "session": map[string]any{"id": "SESSION0002345"}, "successIndicator": "ind1"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/order/"):
			id := strings.TrimPrefix(r.URL.Path, base+"/order/")
			st, ok := status[id]
			if !ok {
				reply(w, http.StatusBadRequest, map[string]any{"result": "ERROR", "error": map[string]any{"cause": "INVALID_REQUEST",
					"explanation": "Unable to find order = " + id + " for merchant = " + mid}})
				return
			}
			order := session["order"].(map[string]any)
			reply(w, http.StatusOK, map[string]any{"id": id, "result": "SUCCESS", "status": st, "amount": order["amount"],
				"totalCapturedAmount": order["amount"], "currency": order["currency"], "reference": id})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	qnb := payments.NewQNB()
	qnb.AllowHost = func(host string) bool { return "http://"+host == srv.URL }
	e.svc.Payments.SetGateway(payments.ProviderQNB, qnb)

	// A live gateway address is checked: only Mastercard Gateway hosts.
	status2, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/qnb"), map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"merchant_id": mid, "api_password": password, "gateway_url": "https://example.com"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status2, "%v", out)
	e.enable("qnb", map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"merchant_id": mid, "api_password": password, "gateway_url": srv.URL}})
	st, out := e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/qnb/test"), nil)
	assert.Equal(t, http.StatusOK, st, "good credentials: the made-up order isn't found: %v", out)

	token, redirect := e.checkoutWith(variant, "qnb")
	assert.Equal(t, srv.URL+"/checkout/pay/SESSION0002345?checkoutVersion=1.0.0", redirect)
	mu.Lock()
	assert.Equal(t, "INITIATE_CHECKOUT", session["apiOperation"])
	interaction := session["interaction"].(map[string]any)
	order := session["order"].(map[string]any)
	assert.Equal(t, "PURCHASE", interaction["operation"])
	assert.Contains(t, interaction["returnUrl"], "/payments/qnb/return?attempt=")
	assert.Equal(t, "QAR", order["currency"])
	attempt := order["id"].(string)
	mu.Unlock()

	ret := func() string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/qnb/return?attempt="+attempt+"&resultIndicator=ind1&sessionVersion=1", "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	// Back before the gateway has the order: still pending.
	assert.Equal(t, "/checkouts/"+token+"?payment=pending", ret())
	mu.Lock()
	status[attempt] = "CAPTURED"
	mu.Unlock()
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret())
	assert.Equal(t, "completed", e.checkoutStatus(token))
	assert.Equal(t, int32(1), orders.created.Load())

	// Declined: the checkout reopens.
	token2, _ := e.checkoutWith(variant, "qnb")
	mu.Lock()
	attempt = session["order"].(map[string]any)["id"].(string)
	status[attempt] = "DECLINED"
	mu.Unlock()
	assert.Equal(t, "/checkouts/"+token2+"?payment=failed", ret())
	assert.Equal(t, "open", e.checkoutStatus(token2))

	// Wrong password: the connection test says so.
	_, list := e.do(plain(e.ownerID), http.MethodGet, e.store("/payments/providers"), nil)
	var version any
	for _, p := range list["data"].([]any) {
		if p.(map[string]any)["provider"] == "qnb" {
			version = p.(map[string]any)["version"]
		}
	}
	e.enable("qnb", map[string]any{"enabled": true, "test_mode": true, "version": version,
		"credentials": map[string]string{"merchant_id": mid, "api_password": "wrong", "gateway_url": srv.URL}})
	st, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/qnb/test"), nil)
	assert.NotEqual(t, http.StatusOK, st, "%v", out)
}
