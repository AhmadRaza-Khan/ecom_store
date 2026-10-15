package adminapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // PayLater's webhook format
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/payments"
)

// fakeGateway records the last payment created and answers status lookups
// from a table the test controls.
type fakeGateway struct {
	t      *testing.T
	mu     sync.Mutex
	auth   string
	last   map[string]any
	status map[string]string
	n      int
}

func (f *fakeGateway) set(ref, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[ref] = status
}

func (f *fakeGateway) get(ref string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.status[ref]
	return s, ok
}

func newFake(t *testing.T, auth string, h func(f *fakeGateway, w http.ResponseWriter, r *http.Request)) (*fakeGateway, *httptest.Server) {
	f := &fakeGateway{t: t, auth: auth, status: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+f.auth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h(f, w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// checkoutWith fills a checkout and pays with a provider: the redirect.
func (e *env) checkoutWith(variant, method string) (token, redirect string) {
	e.t.Helper()
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token = tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com", "phone": "+97455123456", "payment_method": method,
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"extra": map[string]string{"zone": "66", "street": "950", "building": "12"}}})
	require.Equal(e.t, http.StatusOK, status, "%v", view)
	status, out := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"], "payment_method": method})
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	if r, ok := out["redirect"].(string); ok {
		redirect = r
	}
	return token, redirect
}

func (e *env) enable(provider string, body map[string]any) {
	e.t.Helper()
	status, out := e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/"+provider), body)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
}

func (e *env) checkoutStatus(token string) string {
	var s string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT status FROM checkouts WHERE token = $1`, token).Scan(&s))
	return s
}

func TestPaymentGatewaySettings(t *testing.T) {
	e := newEnv(t)
	_, srv := newFake(t, "sk_test_good", func(_ *fakeGateway, w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusNotFound, map[string]any{"errors": []any{map[string]string{"description": "Charge not found"}}})
	})
	tap := payments.NewTap()
	tap.BaseURL = srv.URL
	e.svc.Payments.SetGateway(payments.ProviderTap, tap)

	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/payments/providers"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	byName := map[string]map[string]any{}
	for _, p := range out["data"].([]any) {
		m := p.(map[string]any)
		byName[m["provider"].(string)] = m
	}
	for _, p := range []string{"skipcash", "sadad", "myfatoorah", "tap", "tabby", "tamara", "cod", "bank_transfer", "manual"} {
		require.Contains(t, byName, p)
	}
	assert.Equal(t, true, byName["tap"]["available"], "Tap takes QAR")
	assert.Equal(t, false, byName["tabby"]["available"], "Tabby doesn't take QAR")
	assert.Equal(t, "pay_later", byName["tamara"]["gateway"].(map[string]any)["kind"])
	assert.Contains(t, byName["sadad"]["webhook_url"], "/hooks/payments/sadad/"+e.storeID.String())

	put := func(p string, body map[string]any) (int, map[string]any) {
		return e.do(stepped(e.ownerID), http.MethodPut, e.store("/payments/providers/"+p), body)
	}
	// Required credentials, the key matching the mode.
	status, out = put("tap", map[string]any{"enabled": true, "test_mode": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = put("tap", map[string]any{"enabled": true, "test_mode": false, "credentials": map[string]string{"secret_key": "sk_test_good"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, fmt.Sprint(out), "sk_live_")
	status, out = put("tap", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"secret_key": "sk_test_good"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "••••good", out["credentials"].(map[string]any)["secret_key"], "secrets are masked")
	status, _ = e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/tap/test"), nil)
	assert.Equal(t, http.StatusOK, status)

	// One card provider at a time.
	status, out = put("myfatoorah", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"api_key": "k", "country": "QA"}})
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Contains(t, fmt.Sprint(out), "Tap Payments")
	status, out = put("myfatoorah", map[string]any{"enabled": false, "test_mode": true, "credentials": map[string]string{"api_key": "k", "country": "QA"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "QA", out["credentials"].(map[string]any)["country"], "a non-secret setting shows as entered")

	// Pay later needs its currency.
	status, out = put("tabby", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"secret_key": "sk_test_x", "merchant_code": "m"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, fmt.Sprint(out), "AED")

	// Manual methods.
	status, out = put("bank_transfer", map[string]any{"enabled": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = put("manual", map[string]any{"enabled": true, "instructions": "Pay at our shop."})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = put("manual", map[string]any{"enabled": true, "name": "Pay at the store", "instructions": "Pay at our shop in Lusail."})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Pay at the store", out["manual"].(map[string]any)["name"])

	status, _ = put("paypal", map[string]any{"enabled": true})
	assert.Equal(t, http.StatusNotFound, status)
	status, out = e.do(plain(e.ownerID), http.MethodPut, e.store("/payments/providers/tap"), map[string]any{"enabled": false})
	assert.Contains(t, []string{"step_up_required", "mfa_required"}, out["code"], "changes need a recent sign-in: %d %v", status, out)
}

func TestTapCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	f, srv := newFake(t, "sk_test_tap", func(f *fakeGateway, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/charges":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			f.mu.Lock()
			f.n++
			id := fmt.Sprintf("chg_TS0%d1234567", f.n)
			f.last, f.status[id] = body, "INITIATED"
			f.mu.Unlock()
			reply(w, http.StatusOK, map[string]any{"id": id, "status": "INITIATED", "transaction": map[string]any{"url": "https://pay.tap.test/" + id}})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v2/charges/"):
			id := strings.TrimPrefix(r.URL.Path, "/v2/charges/")
			st, ok := f.get(id)
			if !ok {
				reply(w, http.StatusNotFound, map[string]any{})
				return
			}
			f.mu.Lock()
			ref := f.last["reference"].(map[string]any)["transaction"]
			amount := f.last["amount"]
			f.mu.Unlock()
			reply(w, http.StatusOK, map[string]any{"id": id, "status": st, "amount": amount, "currency": "QAR", "reference": map[string]any{"transaction": ref}})
		}
	})
	tap := payments.NewTap()
	tap.BaseURL = srv.URL
	e.svc.Payments.SetGateway(payments.ProviderTap, tap)
	e.enable("tap", map[string]any{"enabled": true, "test_mode": true, "credentials": map[string]string{"secret_key": "sk_test_tap"}})

	token, redirect := e.checkoutWith(variant, "tap")
	require.True(t, strings.HasPrefix(redirect, "https://pay.tap.test/chg_"), redirect)
	id := strings.TrimPrefix(redirect, "https://pay.tap.test/")
	f.mu.Lock()
	assert.Equal(t, "src_all", f.last["source"].(map[string]any)["id"], "Tap's hosted page")
	assert.Contains(t, f.last["redirect"].(map[string]any)["url"], "/payments/tap/return?attempt=")
	assert.Contains(t, f.last["post"].(map[string]any)["url"], "/hooks/payments/tap/"+e.storeID.String())
	assert.Equal(t, "974", f.last["customer"].(map[string]any)["phone"].(map[string]any)["country_code"])
	f.mu.Unlock()

	ret := func(q string) string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/tap/return?"+q, "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	assert.Equal(t, "/checkouts/"+token+"?payment=pending", ret("tap_id="+id))
	f.set(id, "CAPTURED")
	// A signed webhook settles it; the hashstring is recorded as valid.
	hooks := chi.NewRouter()
	e.svc.Payments.WebhookRoutes(hooks)
	charge := map[string]any{"id": id, "status": "CAPTURED", "amount": 65, "currency": "QAR",
		"reference": map[string]any{"gateway": "g1", "payment": "p1"}, "transaction": map[string]any{"created": "1700000000000"}}
	m := hmac.New(sha256.New, []byte("sk_test_tap"))
	m.Write([]byte("x_id" + id + "x_amount65.00x_currencyQARx_gateway_referenceg1x_payment_referencep1x_statusCAPTUREDx_created1700000000000"))
	raw, _ := json.Marshal(charge)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/payments/tap/"+e.storeID.String(), bytes.NewReader(raw))
	req.Header.Set("hashstring", hex.EncodeToString(m.Sum(nil)))
	rec := httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var sigOK bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT signature_ok FROM gateway_webhook_events WHERE provider = 'tap'`).Scan(&sigOK))
	assert.True(t, sigOK)
	assert.Equal(t, "completed", e.checkoutStatus(token))
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret("tap_id="+id))
	assert.Equal(t, int32(1), orders.created.Load())

	// Declined: the checkout reopens.
	token2, redirect2 := e.checkoutWith(variant, "tap")
	id2 := strings.TrimPrefix(redirect2, "https://pay.tap.test/")
	f.set(id2, "DECLINED")
	assert.Equal(t, "/checkouts/"+token2+"?payment=failed", ret("tap_id="+id2))
	assert.Equal(t, "open", e.checkoutStatus(token2))
}

func TestMyFatoorahCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	envelope := func(w http.ResponseWriter, data any) {
		reply(w, http.StatusOK, map[string]any{"IsSuccess": true, "Data": data})
	}
	f, srv := newFake(t, "mf-token", func(f *fakeGateway, w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.URL.Path {
		case "/v2/SendPayment":
			f.mu.Lock()
			f.n++
			inv := fmt.Sprint(5000 + f.n)
			f.last, f.status[inv] = body, "Pending"
			f.mu.Unlock()
			envelope(w, map[string]any{"InvoiceId": 5000 + f.n, "InvoiceURL": "https://pay.myfatoorah.test/" + inv})
		case "/v2/GetPaymentStatus":
			key := fmt.Sprint(body["Key"])
			if body["KeyType"] == "PaymentId" {
				key = strings.TrimPrefix(key, "07")
			}
			st, ok := f.get(key)
			if !ok {
				reply(w, http.StatusOK, map[string]any{"IsSuccess": false, "Message": "No invoice"})
				return
			}
			f.mu.Lock()
			ref := f.last["CustomerReference"]
			f.mu.Unlock()
			envelope(w, map[string]any{"InvoiceId": json.Number(key), "InvoiceStatus": st, "InvoiceValue": 21.4, "CustomerReference": ref,
				"InvoiceTransactions": []any{map[string]any{"PaymentId": "07" + key, "TransactionStatus": map[string]string{"Paid": "Succss", "Pending": "InProgress"}[st]}}})
		}
	})
	mf := payments.NewMyFatoorah()
	mf.TestURL = srv.URL
	e.svc.Payments.SetGateway(payments.ProviderMyFatoorah, mf)
	e.enable("myfatoorah", map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"api_key": "mf-token", "country": "QA", "webhook_secret": "mf-hook"}})

	token, redirect := e.checkoutWith(variant, "myfatoorah")
	inv := strings.TrimPrefix(redirect, "https://pay.myfatoorah.test/")
	f.mu.Lock()
	assert.Equal(t, "LNK", f.last["NotificationOption"])
	assert.Equal(t, "QAR", f.last["DisplayCurrencyIso"])
	assert.Equal(t, "55123456", f.last["CustomerMobile"])
	f.mu.Unlock()

	// Paid (the sandbox converts to KWD: the invoice is matched, not the amount).
	f.set(inv, "Paid")
	res, _ := e.shopper().do(http.MethodGet, "/payments/myfatoorah/return?attempt=x&paymentId=07"+inv, "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/checkouts/"+token+"/thank-you", res.Header.Get("Location"))
	assert.Equal(t, int32(1), orders.created.Load())

	// A webhook (version 2) signed with the webhook secret.
	hooks := chi.NewRouter()
	e.svc.Payments.WebhookRoutes(hooks)
	sig := hmac.New(sha256.New, []byte("mf-hook"))
	sig.Write([]byte("Invoice.Id=" + inv + ",Invoice.Status=PAID,Transaction.Status=SUCCESS,Transaction.PaymentId=07" + inv + ",Invoice.ExternalIdentifier="))
	raw, _ := json.Marshal(map[string]any{"Event": map[string]any{"Code": 1, "Reference": "WH-1"}, "Data": map[string]any{
		"Invoice": map[string]any{"Id": inv, "Status": "PAID"}, "Transaction": map[string]any{"Status": "SUCCESS", "PaymentId": "07" + inv}}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/payments/myfatoorah/"+e.storeID.String(), bytes.NewReader(raw))
	req.Header.Set("MyFatoorah-Signature", base64.StdEncoding.EncodeToString(sig.Sum(nil)))
	rec := httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var sigOK bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT signature_ok FROM gateway_webhook_events WHERE provider = 'myfatoorah'`).Scan(&sigOK))
	assert.True(t, sigOK)
	assert.Equal(t, int32(1), orders.created.Load(), "still one order")

	// The buyer cancels at MyFatoorah: back to checkout.
	token2, _ := e.checkoutWith(variant, "myfatoorah")
	var attempt string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT id FROM payment_attempts WHERE checkout_token = $1`, token2).Scan(&attempt))
	res, _ = e.shopper().do(http.MethodGet, "/payments/myfatoorah/return?attempt="+attempt+"&cancel=1", "", nil)
	assert.Equal(t, "/checkouts/"+token2+"?payment=failed", res.Header.Get("Location"))
	assert.Equal(t, "open", e.checkoutStatus(token2))
}

func sadadSig(secret string, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	s := secret
	for _, k := range keys {
		s += params[k]
	}
	sum := sha256.Sum256([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func TestSadadCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	e.enable("sadad", map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"merchant_id": "7015085", "secret_key": "sadad-secret", "website": "shop.sooquna.test"}})

	token, redirect := e.checkoutWith(variant, "sadad")
	require.True(t, strings.HasPrefix(redirect, "/payments/sadad/pay/"), redirect)
	attempt := strings.TrimPrefix(redirect, "/payments/sadad/pay/")

	// Our page posts the signed form to Sadad.
	res, body := e.shopper().do(http.MethodGet, redirect, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	page := string(body)
	assert.Contains(t, page, `action="https://sadadqa.com/webpurchase"`)
	assert.Contains(t, res.Header.Get("Content-Security-Policy"), "form-action https://sadadqa.com")
	field := func(name string) string {
		m := regexp.MustCompile(`name="` + regexp.QuoteMeta(name) + `" value="([^"]*)"`).FindStringSubmatch(page)
		require.NotNil(t, m, name)
		return strings.ReplaceAll(m[1], "&#43;", "+")
	}
	params := map[string]string{}
	for _, k := range []string{"merchant_id", "ORDER_ID", "TXN_AMOUNT", "WEBSITE", "CALLBACK_URL", "MOBILE_NO", "EMAIL", "txnDate"} {
		params[k] = strings.ReplaceAll(field(k), "&amp;", "&")
	}
	assert.Equal(t, attempt, params["ORDER_ID"])
	assert.Equal(t, "97455123456", params["MOBILE_NO"])
	assert.Equal(t, sadadSig("sadad-secret", params), field("signature"))

	post := func(fields map[string]string) string {
		form := url.Values{}
		for k, v := range fields {
			form.Set(k, v)
		}
		res, _ := e.shopper().do(http.MethodPost, "/payments/sadad/return", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	cb := map[string]string{"MID": "7015085", "ORDERID": attempt, "RESPCODE": "3", "RESPMSG": "Txn Success", "STATUS": "TXN_SUCCESS",
		"TXNAMOUNT": params["TXN_AMOUNT"], "transaction_number": "SD2883696582255", "transaction_status": "3", "website_ref_no": attempt, "issandboxmode": "1"}
	// Tampered: the signature doesn't match, nothing is settled.
	forged := map[string]string{"checksumhash": "BAD"}
	for k, v := range cb {
		forged[k] = v
	}
	assert.Equal(t, "/checkouts/"+token+"?payment=pending", post(forged))
	assert.Equal(t, int32(0), orders.created.Load())
	cb["checksumhash"] = sadadSig("sadad-secret", cb)
	assert.Equal(t, "/checkouts/"+token+"/thank-you", post(cb))
	assert.Equal(t, int32(1), orders.created.Load())
	res, _ = e.shopper().do(http.MethodGet, redirect, "", nil)
	assert.Equal(t, http.StatusSeeOther, res.StatusCode, "a settled payment's form isn't shown again")
}

func TestBankTransferCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	e.enable("bank_transfer", map[string]any{"enabled": true, "instructions": "QNB · IBAN QA00 QNBA 0000 0000 1234"})

	token, redirect := e.checkoutWith(variant, "bank_transfer")
	assert.Equal(t, "/checkouts/"+token+"/thank-you", redirect, "nothing to pay online: the order is placed")
	assert.Equal(t, "completed", e.checkoutStatus(token))
	assert.Equal(t, int32(1), orders.created.Load())
	var status string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT status FROM payment_attempts WHERE provider = 'bank_transfer'`).Scan(&status))
	assert.Equal(t, "pending", status)
	_, page := e.shopper().page("/checkouts/" + token + "/thank-you")
	assert.Contains(t, page, "How to pay: Bank transfer")
	assert.Contains(t, page, "IBAN QA00 QNBA 0000 0000 1234")
}

func TestPayLaterCheckout(t *testing.T) {
	e := newEnv(t)
	variant := e.storeWithStock()
	orders := &fakeOrders{}
	e.svc.Checkout.SetOrders(orders)
	var tokens int
	f, srv := newFake(t, "pl-token", func(f *fakeGateway, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/paylater/merchant-portal/v2/web-checkout":
			var body map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			f.mu.Lock()
			f.last, f.status[body["order_id"].(string)] = body, "1"
			f.mu.Unlock()
			reply(w, http.StatusOK, map[string]any{"paymentLinkUrl": "https://payments.paylater.test/paylink/" + body["order_id"].(string)})
		case r.Method == http.MethodGet && r.URL.Path == "/api/paylater/merchant-portal/v2/web-checkout/status":
			id := r.URL.Query().Get("order_id")
			st, ok := f.get(id)
			if !ok {
				reply(w, http.StatusOK, map[string]any{"message": "Order not initiated", "status": 0})
				return
			}
			reply(w, http.StatusOK, map[string]any{"payLaterOrderId": "PL1", "merchantReference": id, "status": json.Number(st)})
		}
	})
	// The token endpoint takes the client credentials (and no bearer token).
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/realms/api/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("client_secret") != "pl-secret" {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}
		tokens++
		reply(w, http.StatusOK, map[string]any{"access_token": "pl-token", "expires_in": 300})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, srv.URL+r.URL.RequestURI(), r.Body)
		req.Header = r.Header
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	})
	front := httptest.NewServer(mux)
	t.Cleanup(front.Close)
	pl := payments.NewPayLater()
	pl.SandboxURL = front.URL
	e.svc.Payments.SetGateway(payments.ProviderPayLater, pl)
	e.enable("paylater", map[string]any{"enabled": true, "test_mode": true,
		"credentials": map[string]string{"client_id": "sooquna", "client_secret": "pl-secret", "outlet_id": "1000000061", "webhook_secret": "pl-hook"}})
	status, _ := e.do(stepped(e.ownerID), http.MethodPost, e.store("/payments/providers/paylater/test"), nil)
	assert.Equal(t, http.StatusOK, status)

	// Under QAR 300 PayLater isn't offered.
	s := e.shopper()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	_, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com"})
	assert.NotContains(t, view["html"].(map[string]any)["payment"], "PayLater")

	_, err := e.owner.Exec(context.Background(), `UPDATE variants SET price = 35000`)
	require.NoError(t, err)
	token, redirect := e.checkoutWith(variant, "paylater")
	require.True(t, strings.HasPrefix(redirect, "https://payments.paylater.test/paylink/"), redirect)
	attempt := strings.TrimPrefix(redirect, "https://payments.paylater.test/paylink/")
	f.mu.Lock()
	assert.Equal(t, "QAR", f.last["currency"])
	assert.InDelta(t, 365.0, f.last["amount"], 0.001)
	assert.InDelta(t, 1000000061, f.last["outlet_id"], 0.5)
	assert.Contains(t, f.last["success_redirect_url"], "/payments/paylater/return?attempt="+attempt)
	assert.Contains(t, f.last["fail_redirect_url"], "&cancel=1")
	f.mu.Unlock()

	ret := func(q string) string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/paylater/return?"+q, "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	assert.Equal(t, "/checkouts/"+token+"?payment=pending", ret("attempt="+attempt))

	// A signed webhook says success; the status is confirmed with PayLater.
	f.set(attempt, "2")
	ts := "1744792493935"
	sum := md5.Sum([]byte(strings.ToUpper("42" + attempt + "success" + ts)))
	tx := hex.EncodeToString(sum[:])
	m := hmac.New(sha256.New, []byte("pl-hook"))
	m.Write([]byte(tx))
	raw, _ := json.Marshal(map[string]any{"merchantId": 42, "orderId": attempt, "paylaterRef": "PL1", "status": "success",
		"timestamp": json.Number(ts), "txHash": tx, "signature": hex.EncodeToString(m.Sum(nil))})
	hooks := chi.NewRouter()
	e.svc.Payments.WebhookRoutes(hooks)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/payments/paylater/"+e.storeID.String(), bytes.NewReader(raw))
	rec := httptest.NewRecorder()
	hooks.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	var sigOK bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT signature_ok FROM gateway_webhook_events WHERE provider = 'paylater'`).Scan(&sigOK))
	assert.True(t, sigOK)
	assert.Equal(t, "completed", e.checkoutStatus(token))
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret("attempt="+attempt))
	assert.Equal(t, int32(1), orders.created.Load())
	assert.Equal(t, 1, tokens, "the access token is reused")

	// Declined (or abandoned): the fail URL brings the buyer back to checkout.
	token2, redirect2 := e.checkoutWith(variant, "paylater")
	attempt2 := strings.TrimPrefix(redirect2, "https://payments.paylater.test/paylink/")
	f.set(attempt2, "3")
	assert.Equal(t, "/checkouts/"+token2+"?payment=failed", ret("attempt="+attempt2+"&cancel=1"))
	assert.Equal(t, "open", e.checkoutStatus(token2))
}
