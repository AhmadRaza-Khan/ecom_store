package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var skipCashRef = regexp.MustCompile(`https://pay\.skipcash\.test/([0-9a-f-]{36})`)

// TestDraftPaymentLink: a manual order's payment link, sent to the buyer,
// paid online at SkipCash -> one paid order.
func TestDraftPaymentLink(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Link Tee", "50", 10)
	f, srv := newFakeSkipCash(t)
	e.setupSkipCash(f, srv.URL)

	status, d := e.do(owner, http.MethodPost, e.store("/draft-orders"), map[string]any{"email": "maha@example.com", "phone": "+974 5555 1234",
		"lines":            []any{map[string]any{"variant_id": st.variant, "quantity": 2}},
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Maha", "last_name": "Saleh", "city": "Doha", "address1": "Zone 66"}})
	require.Equal(t, http.StatusCreated, status, "%v", d)
	id := d["id"].(string)

	// Copy the link: made once, the same link after.
	status, d = e.do(owner, http.MethodPost, e.store("/draft-orders/"+id+"/payment-link"), nil)
	require.Equal(t, http.StatusOK, status, "%v", d)
	link := d["invoice_url"].(string)
	require.Contains(t, link, "/invoices/inv_")
	token := link[strings.LastIndex(link, "/")+1:]
	status, d = e.do(owner, http.MethodPost, e.store("/draft-orders/"+id+"/payment-link"), nil)
	require.Equal(t, http.StatusOK, status, "%v", d)
	assert.Equal(t, link, d["invoice_url"])

	// Send the invoice.
	status, d = e.do(owner, http.MethodPost, e.store("/draft-orders/"+id+"/send-invoice"), map[string]any{"message": "Thanks for ordering!"})
	require.Equal(t, http.StatusOK, status, "%v", d)
	assert.Equal(t, "invoice_sent", d["status"])
	assert.NotNil(t, d["invoice_sent_at"])
	status, list := e.do(owner, http.MethodGet, e.store("/draft-orders?status=invoice_sent"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.InDelta(t, 1, list["total"], 0)
	var queued int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM river_job WHERE args::text LIKE '%draft_invoice%'`).Scan(&queued))
	assert.Positive(t, queued, "the invoice email is queued")

	// The buyer's page.
	s := e.shopper()
	res, body := s.do(http.MethodGet, "/invoices/"+token, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode, "%s", body)
	assert.Contains(t, string(body), "Complete your payment")
	assert.Contains(t, string(body), `value="skipcash"`)
	assert.Contains(t, string(body), "Link Tee")
	res, _ = s.do(http.MethodGet, "/invoices/inv_doesnotexist0000000000000", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)

	// No method chosen, then a cross-site post: refused.
	res = s.form("/invoices/"+token+"/pay", url.Values{"payment_method": {"cod"}})
	assert.Equal(t, http.StatusUnprocessableEntity, res.StatusCode)
	res = s.form("/invoices/"+token+"/pay", url.Values{"payment_method": {"skipcash"}}, "Origin", "https://evil.example")
	assert.Equal(t, http.StatusForbidden, res.StatusCode)

	// Pay: a page that moves on to SkipCash.
	res, body = s.do(http.MethodPost, "/invoices/"+token+"/pay", "application/x-www-form-urlencoded", strings.NewReader("payment_method=skipcash"))
	require.Equal(t, http.StatusOK, res.StatusCode, "%s", body)
	assert.Contains(t, string(body), `http-equiv="refresh"`)
	m := skipCashRef.FindStringSubmatch(string(body))
	require.NotNil(t, m, "%s", body)
	ref := m[1]
	assert.Equal(t, "100.00", f.amount[ref])

	ret := func() string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/skipcash/return?id="+ref, "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	assert.Equal(t, "/invoices/"+token+"?payment=pending", ret())

	// Paid: the return and duplicate webhooks make one order.
	f.set(ref, 2)
	assert.Equal(t, "/invoices/"+token+"?payment=paid", ret())
	hooks := chi.NewRouter()
	e.svc.Payments.WebhookRoutes(hooks)
	for range 2 {
		raw, _ := json.Marshal(map[string]any{"PaymentId": ref, "Amount": "100.00", "StatusId": 2, "TransactionId": "x"})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/hooks/payments/skipcash/"+e.storeID.String(), bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		hooks.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)
	}
	status, d = e.do(owner, http.MethodGet, e.store("/draft-orders/"+id), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "completed", d["status"])
	require.NotNil(t, d["order_id"])
	var orders int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM orders`).Scan(&orders))
	assert.Equal(t, 1, orders)
	o := e.order(d["order_id"].(string))
	assert.Equal(t, "paid", o["financial_status"])
	var gref, provider string
	var amount int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT gateway_ref, provider, amount FROM payment_transactions WHERE order_id = $1`,
		d["order_id"]).Scan(&gref, &provider, &amount))
	assert.Equal(t, ref, gref)
	assert.Equal(t, "skipcash", provider)
	assert.Equal(t, int64(10000), amount)

	// The page now says paid; the link can't be paid or re-sent.
	res, body = s.do(http.MethodGet, "/invoices/"+token+"?payment=failed", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), "This invoice is paid")
	assert.NotContains(t, string(body), "didn't go through")
	status, _ = e.do(owner, http.MethodPost, e.store("/draft-orders/"+id+"/send-invoice"), map[string]any{})
	assert.GreaterOrEqual(t, status, 400)

	// Without a contact, nothing to send.
	status, d2 := e.do(owner, http.MethodPost, e.store("/draft-orders"), map[string]any{"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}}})
	require.Equal(t, http.StatusCreated, status, "%v", d2)
	status, _ = e.do(owner, http.MethodPost, e.store("/draft-orders/"+d2["id"].(string)+"/send-invoice"), map[string]any{})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
}
