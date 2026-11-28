package adminapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/payments"
)

// tapFake: a Tap test server whose charges are whatever the test sets.
func (e *env) tapFake() *fakeGateway {
	e.t.Helper()
	f, srv := newFake(e.t, "sk_test_tap", func(f *fakeGateway, w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v2/charges":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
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
	return f
}

// Sold out on pre-order: 30% deposit by card at checkout, the order waits
// (scheduled) without stock; stock arrives → released, balance link sent,
// paid → order paid. The maximum holds across checkouts paying at once, and
// a new ship date tells waiting buyers once.
func TestPreorders(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	e.storeWithStock()
	owner := plain(e.ownerID)
	f := e.tapFake()
	phone := e.stocked("Phone X", "100.00", 0)
	var handle string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		phone.variant).Scan(&handle))
	e.setFeature("preorders", ptrBool(true), nil)
	status, out := e.do(owner, http.MethodPut, e.store("/variants/"+phone.variant+"/preorder"), map[string]any{"enabled": true, "deposit_type": "percentage",
		"deposit_value": "30", "balance_due": "fulfillment", "expected_ship_date": "2026-12-20", "max_qty": 2, "auto_switch": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, true, out["active"])

	// The product page sells it as a pre-order.
	_, page := e.storefront().page("/products/" + handle)
	assert.Contains(t, page, "Pre-order")
	assert.Contains(t, page, "Ships around 2026-12-20")

	// Card checkout: the 30% deposit (30.00) and shipping (15.00) charged now.
	token, redirect := e.checkoutWith(phone.variant, "tap")
	require.True(t, strings.HasPrefix(redirect, "https://pay.tap.test/"), redirect)
	f.mu.Lock()
	assert.EqualValues(t, 45, f.last["amount"], "the deposit and shipping, not the balance")
	f.mu.Unlock()

	// Another checkout holding the last unit, then a third finds none left.
	_, redirect2 := e.checkoutWith(phone.variant, "tap")
	require.NotEmpty(t, redirect2)
	s3 := e.shopper()
	st, added := s3.json(http.MethodPost, "/cart/add.js", map[string]any{"id": phone.variant, "quantity": 1})
	assert.Equal(t, http.StatusUnprocessableEntity, st, "both pre-order units are held: %v", added)

	ret := func(q string) string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/tap/return?"+q, "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	id := strings.TrimPrefix(redirect, "https://pay.tap.test/")
	f.set(id, "CAPTURED")
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret("tap_id="+id))
	var orderID string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT completed_order_id FROM checkouts WHERE token = $1`, token).Scan(&orderID))
	o := e.order(orderID)
	assert.Equal(t, "partially_paid", o["financial_status"])
	assert.Equal(t, "scheduled", o["fulfillment_status"])
	assert.Equal(t, "70.00", o["balance"].(map[string]any)["amount"])
	assert.Equal(t, "on_hold", firstFO(o)["status"])
	avail, committed := e.levels(phone.item, phone.location)
	assert.Equal(t, []int{0, 0}, []int{avail, committed}, "no stock taken yet")

	// A new ship date: the waiting buyer is told, once.
	put := map[string]any{"enabled": true, "deposit_type": "percentage", "deposit_value": "30", "balance_due": "fulfillment",
		"expected_ship_date": "2026-12-28", "max_qty": 2, "auto_switch": true}
	for range 2 {
		status, out = e.do(owner, http.MethodPut, e.store("/variants/"+phone.variant+"/preorder"), put)
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	assert.Len(t, e.queuedEmails("preorder_date_changed"), 1)

	// Stock arrives: released, the balance link goes out.
	status, out = e.adjust("pre-1", map[string]any{"inventory_item_id": phone.item, "location_id": phone.location, "state": "available", "set": 5})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	o = e.order(orderID)
	assert.Equal(t, "unfulfilled", o["fulfillment_status"], "released")
	assert.Equal(t, "due", o["balance"].(map[string]any)["status"])
	_, committed = e.levels(phone.item, phone.location)
	assert.Equal(t, 1, committed, "its stock is committed now")
	assert.Len(t, e.queuedEmails("balance_due"), 1)

	// The buyer pays the balance from the order page.
	buyer := e.storefront()
	res := buyer.form("/apps/preorders/"+token+"/balance", url.Values{})
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	balID := strings.TrimPrefix(res.Header.Get("Location"), "https://pay.tap.test/")
	f.mu.Lock()
	assert.EqualValues(t, 70, f.last["amount"])
	f.mu.Unlock()
	f.set(balID, "CAPTURED")
	assert.Equal(t, "/orders/"+token+"?payment=paid", ret("tap_id="+balID))
	o = e.order(orderID)
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "paid", o["balance"].(map[string]any)["status"])

	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/preorders"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}
