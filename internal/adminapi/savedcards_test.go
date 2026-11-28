package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SkipCash saved cards. On a one-time-payment account nothing is kept and
// card buyers get no offer. On a recurring account, the token from a paid
// checkout is kept encrypted; accepting an offer sends the buyer to
// SkipCash with that card (tokenId), and the item is added only once that
// payment confirms. A failed confirmation adds nothing.
func TestSkipCashSavedCard(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	e.storeWithStock()
	shirt := e.stocked("Shirt", "100.00", 5)
	product, _ := e.offerProduct("Belt", "40.00", 5)
	f, srv := newFakeSkipCash(t)
	e.setupSkipCash(f, srv.URL)
	e.setFeature("post_purchase_offers", ptrBool(true), nil)
	e.createOffer(map[string]any{"name": "Belt", "product_id": product, "discount": map[string]any{"type": "fixed_amount", "value": "10.00"}})
	owner := stepped(e.ownerID)

	skipcash := func() map[string]any {
		status, out := e.do(owner, http.MethodGet, e.store("/payments/providers"), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		for _, p := range out["data"].([]any) {
			if m := p.(map[string]any); m["provider"] == "skipcash" {
				return m
			}
		}
		t.Fatal("no skipcash")
		return nil
	}
	sc := skipcash()
	assert.Equal(t, "one_time", sc["account_type"], "one-time payments by default")
	assert.Equal(t, false, sc["post_purchase_charge"])

	ret := func(id string) string {
		res, _ := e.shopper().do(http.MethodGet, "/payments/skipcash/return?id="+id, "", nil)
		require.Equal(t, http.StatusSeeOther, res.StatusCode)
		return res.Header.Get("Location")
	}
	paidCheckout := func() (token, orderID string) {
		token, redirect := e.checkoutWith(shirt.variant, "skipcash")
		id := strings.TrimPrefix(redirect, "https://pay.skipcash.test/")
		f.mu.Lock()
		f.tokens[id] = "tok_saved_card_123"
		f.mu.Unlock()
		f.set(id, 2)
		assert.Equal(t, "/checkouts/"+token+"/thank-you", ret(id))
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT completed_order_id FROM checkouts WHERE token = $1`, token).Scan(&orderID))
		return token, orderID
	}
	keptCard := func(token string) bool {
		var kept bool
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT card_token_enc IS NOT NULL FROM payment_attempts WHERE checkout_token = $1`,
			token).Scan(&kept))
		return kept
	}

	// One-time account: the token isn't kept, no offer.
	token, _ := paidCheckout()
	assert.False(t, keptCard(token))
	res, _ := e.shopper().do(http.MethodGet, "/checkouts/"+token+"/thank-you", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode, "no offer for a one-time account")

	// Recurring account.
	status, out := e.do(owner, http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true, "test_mode": true,
		"account_type": "recurring", "version": sc["version"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "recurring", out["account_type"])
	assert.Equal(t, true, out["post_purchase_charge"])
	status, out = e.do(owner, http.MethodPut, e.store("/payments/providers/skipcash"), map[string]any{"enabled": true, "test_mode": true, "account_type": "monthly",
		"version": out["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	sent := e.queued("order_confirmation") // the one-time order's
	token, orderID := paidCheckout()
	require.True(t, keptCard(token))
	var enc []byte
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT card_token_enc FROM payment_attempts WHERE checkout_token = $1`, token).Scan(&enc))
	assert.NotContains(t, string(enc), "tok_saved_card_123", "encrypted")
	assert.Equal(t, sent, e.queued("order_confirmation"), "the confirmation waits for the offer")

	s := e.shopper()
	res, page := s.do(http.MethodGet, "/checkouts/"+token+"/offer", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(page), "already filled in")
	view := viewRe.FindStringSubmatch(string(page))[1]
	accept := func() shopRes {
		return s.form("/checkouts/"+token+"/offer", url.Values{"view": {view}, "answer": {"accept"}})
	}
	res = accept()
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	payURL := res.Header.Get("Location")
	require.True(t, strings.HasPrefix(payURL, "https://pay.skipcash.test/"), payURL)
	f.mu.Lock()
	assert.Equal(t, "tok_saved_card_123", f.last["tokenId"], "the saved card")
	assert.Equal(t, "30.00", f.last["amount"])
	created := f.created
	f.mu.Unlock()
	lines := func(order string) int {
		var n int
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM order_lines WHERE order_id = $1`, order).Scan(&n))
		return n
	}
	assert.Equal(t, 1, lines(orderID), "nothing added before the payment confirms")

	// A second click goes back to the same payment.
	res = accept()
	assert.Equal(t, payURL, res.Header.Get("Location"))
	assert.Equal(t, created, f.created, "no second payment")
	_, page = s.do(http.MethodGet, "/checkouts/"+token+"/offer", "", nil)
	assert.Contains(t, string(page), "Confirming your payment")

	// The buyer comes back before SkipCash settles, then it does.
	id := strings.TrimPrefix(payURL, "https://pay.skipcash.test/")
	assert.Equal(t, "/checkouts/"+token+"/offer", ret(id))
	f.set(id, 2)
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret(id))
	assert.Equal(t, 2, lines(orderID), "added")
	o := e.order(orderID)
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "130.00", o["subtotal"])
	var result string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT result FROM post_purchase_offer_views WHERE id = $1`, view).Scan(&result))
	assert.Equal(t, "accepted", result)
	assert.Equal(t, sent+1, e.queued("order_confirmation"), "sent with the item in")
	assert.Equal(t, "/checkouts/"+token+"/thank-you", ret(id), "a repeat changes nothing")
	assert.Equal(t, 2, lines(orderID))

	// The bank code fails: nothing added, the buyer is told.
	token2, order2 := paidCheckout()
	_, page = s.do(http.MethodGet, "/checkouts/"+token2+"/offer", "", nil)
	view = viewRe.FindStringSubmatch(string(page))[1]
	res = s.form("/checkouts/"+token2+"/offer", url.Values{"view": {view}, "answer": {"accept"}})
	id = strings.TrimPrefix(res.Header.Get("Location"), "https://pay.skipcash.test/")
	f.set(id, 4)
	assert.Equal(t, "/checkouts/"+token2+"/thank-you?offer=payment_failed", ret(id))
	assert.Equal(t, 1, lines(order2))
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT result FROM post_purchase_offer_views WHERE id = $1`, view).Scan(&result))
	assert.Equal(t, "payment_failed", result)
}
