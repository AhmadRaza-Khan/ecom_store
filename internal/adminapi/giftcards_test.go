package adminapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/giftcards"
)

// giftCheckout starts a checkout with contact, address and shipping filled in.
func (e *env) giftCheckout(s *shopper, variant string, props map[string]string) string {
	e.t.Helper()
	body := map[string]any{"id": variant, "quantity": 1}
	if props != nil {
		body["properties"] = props
	}
	status, out := s.json(http.MethodPost, "/cart/add.js", body)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"email": "noor@example.com", "phone": "+97455123456",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Noor", "last_name": "Hassan", "city": "Doha",
			"address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(e.t, http.StatusOK, status, "%v", view)
	return token
}

// checkoutPricing reads a checkout's saved pricing.
func (e *env) checkoutPricing(token string) map[string]any {
	e.t.Helper()
	var raw []byte
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT pricing FROM checkouts WHERE token = $1`, token).Scan(&raw))
	var m map[string]any
	require.NoError(e.t, jsonUnmarshal(raw, &m))
	return m
}

func TestGiftCards(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock() // 50.00 + 15.00 shipping
	owner := plain(e.ownerID)
	stepped := stepped(e.ownerID)
	ctx := context.Background()
	s := e.storefront()

	// Off (or not on the plan): staff can't issue.
	status, out := e.do(owner, http.MethodPost, e.store("/gift-cards"), map[string]any{"value": "100"})
	require.Equal(t, http.StatusForbidden, status, "%v", out)
	e.setFeature("gift_cards", ptrBool(true), nil)

	status, big := e.do(owner, http.MethodPost, e.store("/gift-cards"), map[string]any{"value": "100.00", "note": "Influencer"})
	require.Equal(t, http.StatusCreated, status, "%v", big)
	bigCode := big["code"].(string)
	assert.Len(t, strings.ReplaceAll(bigCode, " ", ""), 16)
	assert.Equal(t, float64(10000), big["balance"])
	status, again := e.do(owner, http.MethodGet, e.store("/gift-cards/"+big["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Nil(t, again["code"], "the code is shown once")
	assert.Len(t, again["transactions"], 1)

	// Paid in full with a gift card: no payment method needed.
	token := e.giftCheckout(s, variant, nil)
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"add_code": strings.ToLower(bigCode)})
	require.Equal(t, http.StatusOK, status, "%v", view)
	pricing := e.checkoutPricing(token)
	assert.Equal(t, float64(6500), pricing["gift_card_total"])
	assert.Equal(t, float64(0), pricing["total_due"])
	assert.NotContains(t, view["blockers"], "payments")
	_, page := s.page("/checkouts/" + token)
	assert.Contains(t, page, "Your gift cards cover this order")
	status, done := s.api(http.MethodPost, token, "/complete", map[string]any{"signature": view["signature"]})
	require.Equal(t, http.StatusOK, status, "%v", done)
	orderID := done["order_id"].(string)
	o := e.order(orderID)
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "gift_card", o["payment_method"])
	status, card := e.do(owner, http.MethodGet, e.store("/gift-cards/"+big["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(3500), card["balance"])
	var provider string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT provider FROM payment_transactions WHERE order_id = $1 AND kind = 'sale'`, orderID).Scan(&provider))
	assert.Equal(t, "gift_card", provider)

	// Part with a gift card, the rest cash on delivery.
	status, small := e.do(owner, http.MethodPost, e.store("/gift-cards"), map[string]any{"value": "10", "code": "SMALL-CARD-2026"})
	require.Equal(t, http.StatusCreated, status, "%v", small)
	var version int
	_ = e.owner.QueryRow(ctx, `SELECT version FROM payment_providers WHERE provider = 'cod' AND store_id = $1`, e.storeID).Scan(&version)
	status, out = e.do(stepped, http.MethodPut, e.store("/payments/providers/cod"), map[string]any{"enabled": true, "version": version})
	require.Equal(t, http.StatusOK, status, "%v", out)
	token2 := e.giftCheckout(s, variant, nil)
	status, view = s.api(http.MethodPatch, token2, "", map[string]any{"add_code": "small card 2026"})
	require.Equal(t, http.StatusOK, status, "%v", view)
	assert.Equal(t, float64(5500), e.checkoutPricing(token2)["total_due"])
	assert.Contains(t, view["html"].(map[string]any)["summary"], "Total due")
	status, done = s.api(http.MethodPost, token2, "/complete", map[string]any{"signature": view["signature"], "payment_method": "cod"})
	require.Equal(t, http.StatusOK, status, "%v", done)
	o2 := e.order(done["order_id"].(string))
	assert.Equal(t, "partially_paid", o2["financial_status"])

	// Refunds go back to the card that paid first.
	status, ro := e.do(owner, http.MethodPost, e.store("/orders/"+orderID+"/refunds"), map[string]any{"amount": "20.00", "idempotency_key": "g1"})
	require.Equal(t, http.StatusCreated, status, "%v", ro)
	_, card = e.do(owner, http.MethodGet, e.store("/gift-cards/"+big["id"].(string)), nil)
	assert.Equal(t, float64(5500), card["balance"])

	// Disabled cards don't apply.
	status, out = e.do(owner, http.MethodPost, e.store("/gift-cards/"+small["id"].(string)+"/disable"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	token3 := e.giftCheckout(s, variant, nil)
	status, out = s.api(http.MethodPatch, token3, "", map[string]any{"add_code": "SMALLCARD2026"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, out["detail"], "disabled")

	// Adjust with a reason.
	status, card = e.do(owner, http.MethodPost, e.store("/gift-cards/"+big["id"].(string)+"/adjust"), map[string]any{"amount": "-5.50",
		"reason": "Goodwill correction", "version": card["version"]})
	require.Equal(t, http.StatusOK, status, "%v", card)
	assert.Equal(t, float64(4950), card["balance"])
	status, out = e.do(owner, http.MethodPost, e.store("/gift-cards/"+big["id"].(string)+"/adjust"), map[string]any{"amount": "-500",
		"reason": "x", "version": card["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// Buying a gift card for someone: the card is issued and emailed to
	// them once the order is paid, and the line fulfilled.
	gift := e.createProduct(map[string]any{"title": "Gift card", "status": "active", "gift_card": true,
		"variants": []map[string]any{{"price": "40", "requires_shipping": false}}})
	giftVariant := e.variantOf(gift, 0)
	_, ppage := s.page("/products/" + gift["handle"].(string))
	assert.Contains(t, ppage, `name="properties[Recipient email]"`)
	s2 := e.storefront()
	token4 := e.giftCheckout(s2, giftVariant, map[string]string{"Recipient email": "friend@example.com", "Recipient name": "Lina",
		"Message": "Happy Eid!"})
	status, view = s2.api(http.MethodPatch, token4, "", map[string]any{"add_code": bigCode, "billing_address": map[string]any{"country_code": "QA",
		"first_name": "Noor", "last_name": "Hassan", "city": "Doha", "address1": "Building 12, Street 950, Zone 66"}})
	require.Equal(t, http.StatusOK, status, "%v", view)
	status, done = s2.api(http.MethodPost, token4, "/complete", map[string]any{"signature": view["signature"]})
	require.Equal(t, http.StatusOK, status, "%v", done)
	giftOrder := done["order_id"].(string)
	e.drainEvents()
	var lastSent string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT last4 FROM gift_cards WHERE order_id = $1 AND source = 'purchase'`, giftOrder).Scan(&lastSent))
	mails := e.queuedEmails("gift_card_received")
	require.Len(t, mails, 1)
	vars := mails[0]["vars"].(map[string]any)
	assert.Contains(t, vars["code"], lastSent)
	assert.Contains(t, vars["message"], "Happy Eid!")
	var fjob []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT args FROM river_job WHERE kind = 'giftcards.fulfil' ORDER BY id DESC LIMIT 1`).Scan(&fjob))
	var fa giftcards.FulfilArgs
	require.NoError(t, jsonUnmarshal(fjob, &fa))
	require.NoError(t, (&giftcards.FulfilWorker{GiftCards: e.svc.GiftCards}).Work(ctx, &river.Job[giftcards.FulfilArgs]{Args: fa}))
	assert.Equal(t, "fulfilled", e.order(giftOrder)["fulfillment_status"])

	// The buyer (or friend) checks the balance on the store.
	friendCode := vars["code"].(string)
	res, body := s.do(http.MethodPost, "/gift_cards/check", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"code": {friendCode}}.Encode()))
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), "40.00")
	assert.Contains(t, string(body), lastSent)
	res, body = s.do(http.MethodPost, "/gift_cards/check", "application/x-www-form-urlencoded", strings.NewReader("code=AAAABBBBCCCCDDDD"))
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.Contains(t, string(body), "couldn&#39;t find")

	// The list finds cards by their last 4.
	status, list := e.do(owner, http.MethodGet, e.store("/gift-cards?q="+lastSent), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 1)
}
