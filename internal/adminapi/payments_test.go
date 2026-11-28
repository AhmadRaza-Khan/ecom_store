package adminapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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

	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// fakeSkipCash mimics SkipCash's API: it checks the request signature and
// the client id, and lets the test set each payment's status.
type fakeSkipCash struct {
	t        *testing.T
	clientID string
	secret   string
	mu       sync.Mutex
	status   map[string]int    // payment id -> statusId
	amount   map[string]string // payment id -> amount
	tokens   map[string]string // payment id -> the saved card's tokenId
	last     map[string]string // the last payment request's body
	created  int
}

func newFakeSkipCash(t *testing.T) (*fakeSkipCash, *httptest.Server) {
	f := &fakeSkipCash{t: t, clientID: "client-123", secret: "key-secret-abc", status: map[string]int{}, amount: map[string]string{},
		tokens: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeSkipCash) sign(fields [][2]string) string {
	var parts []string
	for _, kv := range fields {
		if kv[1] != "" {
			parts = append(parts, kv[0]+"="+kv[1])
		}
	}
	m := hmac.New(sha256.New, []byte(f.secret))
	m.Write([]byte(strings.Join(parts, ",")))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func (f *fakeSkipCash) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/payments":
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		want := f.sign([][2]string{{"Uid", b["uid"]}, {"KeyId", b["keyId"]}, {"Amount", b["amount"]}, {"FirstName", b["firstName"]},
			{"LastName", b["lastName"]}, {"Phone", b["phone"]}, {"Email", b["email"]}, {"Street", b["street"]}, {"City", b["city"]},
			{"State", b["state"]}, {"Country", b["country"]}, {"PostalCode", b["postalCode"]}, {"TransactionId", b["transactionId"]}})
		if r.Header.Get("Authorization") != want {
			reply(http.StatusUnauthorized, map[string]any{"hasError": true, "errorMessage": "Invalid signature"})
			return
		}
		if len(b["state"]) > 2 { // validated after the signature, like the real API
			reply(http.StatusBadRequest, map[string]any{"hasError": true, "errorMessage": "The length of 'State' must be 2 characters or fewer."})
			return
		}
		id := uuid.NewString()
		f.status[id], f.amount[id] = 1, b["amount"]
		f.last = b
		f.created++
		reply(http.StatusOK, map[string]any{"resultObj": map[string]any{"id": id, "payUrl": "https://pay.skipcash.test/" + id}})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/payments/"):
		if r.Header.Get("Authorization") != f.clientID {
			reply(http.StatusUnauthorized, map[string]any{"hasError": true})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/payments/")
		st, ok := f.status[id]
		if !ok {
			reply(http.StatusNotFound, map[string]any{"hasError": true, "errorMessage": "Payment not found"})
			return
		}
		token := f.tokens[id]
		if token == "" {
			token = "NA" // SkipCash's "no saved card"
		}
		reply(http.StatusOK, map[string]any{"resultObj": map[string]any{"id": id, "statusId": st, "amount": f.amount[id], "tokenId": token}})
	default:
		reply(http.StatusNotFound, map[string]any{"hasError": true})
	}
}

func (f *fakeSkipCash) set(id string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = status
}

// setupSkipCash points the service at the fake and enables SkipCash.
func (e *env) setupSkipCash(f *fakeSkipCash, url string) {
	e.t.Helper()
	g := payments.NewSkipCash()
	g.SandboxURL, g.LiveURL = url, url
	e.svc.Payments.SetSkipCash(g)
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{
		"enabled": true, "test_mode": true, "client_id": f.clientID, "key_id": "key-1", "key_secret": f.secret, "webhook_key": "hook-key"})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
}

func TestPaymentSettings(t *testing.T) {
	e := newEnv(t)
	f, srv := newFakeSkipCash(t)
	g := payments.NewSkipCash()
	g.SandboxURL, g.LiveURL = srv.URL, srv.URL
	e.svc.Payments.SetSkipCash(g)

	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/payments/providers"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	sc := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "skipcash", sc["provider"])
	assert.Equal(t, false, sc["configured"])
	assert.Contains(t, sc["return_url"], "/payments/skipcash/return")
	assert.Contains(t, sc["webhook_url"], "/hooks/payments/skipcash/"+e.storeID.String())

	// The admin checks the step-up before opening the form.
	status, out = e.do(stepped(e.ownerID), http.MethodGet, "/admin/v1/me/step-up", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Greater(t, out["valid_for"], float64(200))
	_, out = e.do(plain(e.ownerID), http.MethodGet, "/admin/v1/me/step-up", nil)
	assert.Contains(t, []string{"step_up_required", "mfa_required"}, out["code"])

	// Changing payment settings needs a recent second factor.
	body := map[string]any{"enabled": true, "test_mode": true, "client_id": f.clientID, "key_id": "key-1", "key_secret": f.secret}
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), body)
	assert.Contains(t, []string{"step_up_required", "mfa_required"}, out["code"], "%d %v", status, out)
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "credentials are needed to enable: %v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), body)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "••••-abc", out["credentials"].(map[string]any)["key_secret"], "shown masked")

	// Stored encrypted.
	var enc []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT credentials_enc FROM payment_providers WHERE provider = 'skipcash'`).Scan(&enc))
	assert.False(t, bytes.Contains(enc, []byte(f.secret)))

	// Leaving a field blank keeps it; the connection test reaches SkipCash.
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true, "test_mode": true,
		"key_secret": "", "version": out["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/skipcash/test"), nil)
	assert.Equal(t, http.StatusOK, status, "%v", out)
	f.secret = "rotated-secret" // the test also signs a request, so a wrong key secret fails it
	status, _ = e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/skipcash/test"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	f.secret = "key-secret-abc"
	f.clientID = "rotated" // SkipCash no longer accepts the stored client id
	status, _ = e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/skipcash/test"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Zero(t, f.created, "testing never creates a payment")

	// The webhook key pasted as the key secret is caught on save.
	var version int32
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT version FROM payment_providers WHERE provider = 'skipcash'`).Scan(&version))
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true, "test_mode": true,
		"key_secret": "same-key", "webhook_key": "same-key", "version": version})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true, "test_mode": true,
		"client_id": "key-1", "version": version})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "the key id pasted as the client id: %v", out)

	// Cash on delivery with a fee and limits.
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "fee_type": "percent",
		"fee": "2.5", "max_total": "1000", "instructions": "Pay the driver in cash or by card."})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "2.5", out["cod"].(map[string]any)["fee"])
	status, _ = e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "fee_type": "percent",
		"fee": "50", "version": out["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "fees above 20% are refused")

	ok, err := e.svc.Payments.HasPaymentMethod(context.Background(), e.storeID)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestCashOnDeliveryCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "fee_type": "fixed", "fee": "10"})
	require.Equal(t, http.StatusOK, status, "%v", out)

	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com",
		"shipping_address": map[string]any{"country_code": "QA", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	html := view["html"].(map[string]any)
	assert.Contains(t, html["payment"], "Cash on Delivery")
	assert.Contains(t, html["summary"], "Cash on delivery fee")
	assert.Equal(t, float64(7500), view["total"], "50 + 15 shipping + 10 COD fee")

	status, out = s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "completed", out["status"])
	assert.Equal(t, int32(1), orders.created.Load())

	var kind, txStatus, method string
	var amount int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT kind, status, method, amount FROM payment_transactions`).Scan(&kind, &txStatus, &method, &amount))
	assert.Equal(t, "sale", kind)
	assert.Equal(t, "pending", txStatus, "cash is collected on delivery")
	assert.Equal(t, "cod", method)
	assert.Equal(t, int64(7500), amount)
	err := e.tdb.WithStore(context.Background(), e.storeID, func(tx db.TenantTx) error {
		_, err := tx.Exec(context.Background(), `UPDATE payment_transactions SET amount = 0`)
		return err
	})
	assert.ErrorContains(t, err, "permission denied", "the ledger is append-only")
}

func TestSkipCashCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	f, srv := newFakeSkipCash(t)
	e.setupSkipCash(f, srv.URL)

	pay := func() (token, ref string) {
		s := e.shopper()
		s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
		res, _ := s.do(http.MethodGet, "/checkout", "", nil)
		token = tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
		status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com", "payment_method": "skipcash",
			"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
				"address1": "Building 12, Street 950, Zone 66"}})
		require.Equal(t, http.StatusOK, status, "%v", view)
		assert.Contains(t, view["html"].(map[string]any)["payment"], "Credit / debit card")
		status, out := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": "skipcash"})
		require.Equal(t, http.StatusOK, status, "%v", out)
		assert.Equal(t, "processing", out["status"])
		require.Contains(t, out["redirect"], "https://pay.skipcash.test/")
		return token, strings.TrimPrefix(out["redirect"].(string), "https://pay.skipcash.test/")
	}
	ret := func(ref string) string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/skipcash/return?id="+ref+"&statusId=2", "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}

	token, ref := pay()
	// The buyer comes back before SkipCash settled: "?statusId=2" in the URL is ignored.
	assert.Equal(t, "/checkouts/"+token+"?payment=pending", ret(ref))
	assert.Equal(t, int32(0), orders.created.Load())

	// Paid: the return, then three duplicate webhooks -> one order.
	f.set(ref, 2)
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret(ref))
	hooks := chi.NewRouter()
	e.svc.Payments.WebhookRoutes(hooks)
	for range 3 {
		raw, _ := json.Marshal(map[string]any{"PaymentId": ref, "Amount": "65.00", "StatusId": 2, "TransactionId": "x"})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/payments/skipcash/"+e.storeID.String(), bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		hooks.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)
	}
	assert.Equal(t, int32(1), orders.created.Load())
	var txStatus, gref string
	var amount int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status, gateway_ref, amount FROM payment_transactions`).Scan(&txStatus, &gref, &amount))
	assert.Equal(t, "success", txStatus)
	assert.Equal(t, ref, gref)
	assert.Equal(t, int64(6500), amount)
	var events int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM gateway_webhook_events`).Scan(&events))
	assert.Equal(t, 1, events, "duplicate deliveries are stored once")

	// Declined: back to checkout, which reopens with its stock released.
	token2, ref2 := pay()
	f.set(ref2, 4)
	assert.Equal(t, "/checkouts/"+token2+"?payment=failed", ret(ref2))
	var cstatus string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM checkouts WHERE token = $1`, token2).Scan(&cstatus))
	assert.Equal(t, "open", cstatus)
	var reserved int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT coalesce(sum(reserved), 0) FROM inventory_levels`).Scan(&reserved))
	assert.Equal(t, 0, reserved)

	// No return and no webhook: the reconciliation job settles it.
	token3, ref3 := pay()
	f.set(ref3, 2)
	_, err := e.owner.Exec(context.Background(), `UPDATE payment_attempts SET created_at = now() - interval '5 minutes' WHERE gateway_ref = $1`, ref3)
	require.NoError(t, err)
	w := &payments.ReconcileWorker{Payments: e.svc.Payments, Pool: e.plat, Log: e.svc.Payments.Log()}
	require.NoError(t, w.Work(context.Background(), nil))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM checkouts WHERE token = $1`, token3).Scan(&cstatus))
	assert.Equal(t, "completed", cstatus)
	assert.Equal(t, int32(2), orders.created.Load())

	// Abandoned at SkipCash for over an hour: the attempt expires, the checkout reopens.
	token4, ref4 := pay()
	_, err = e.owner.Exec(context.Background(), `UPDATE payment_attempts SET created_at = now() - interval '2 hours' WHERE gateway_ref = $1`, ref4)
	require.NoError(t, err)
	require.NoError(t, w.Work(context.Background(), nil))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM checkouts WHERE token = $1`, token4).Scan(&cstatus))
	assert.Equal(t, "open", cstatus)
	_ = time.Now
}
