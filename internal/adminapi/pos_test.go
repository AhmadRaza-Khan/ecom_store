package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// till sends a POS API request as a device (and, with a session, its staff).
type till struct {
	e       *env
	device  string
	session string
}

func (p *till) do(method, path string, body any) (int, map[string]any) {
	p.e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(p.e.t.Context(), method, "/pos/v1"+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if p.device != "" {
		req.Header.Set("X-POS-Device", p.device)
	}
	if p.session != "" {
		req.Header.Set("Authorization", "Bearer "+p.session)
	}
	rec := httptest.NewRecorder()
	p.e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (p *till) signIn(user uuid.UUID, pin string) {
	p.e.t.Helper()
	status, out := p.do(http.MethodPost, "/session", map[string]any{"user_id": user, "pin": pin})
	require.Equal(p.e.t, http.StatusCreated, status, "%v", out)
	p.session = out["session_token"].(string)
}

func TestPointOfSale(t *testing.T) {
	e := newEnv(t)
	own := plain(e.ownerID)
	ctx := context.Background()
	st := e.stocked("Tee", "25.00", 10)

	// Pair a device at the location.
	status, code := e.do(own, http.MethodPost, e.store("/pos/pairing-codes"), map[string]any{"location_id": st.location, "name": "Front counter"})
	require.Equal(t, http.StatusCreated, status, "%v", code)
	p := &till{e: e}
	status, reg := p.do(http.MethodPost, "/devices/register", map[string]any{"code": code["code"], "platform": "android", "app_version": "1.0.0"})
	require.Equal(t, http.StatusCreated, status, "%v", reg)
	p.device = reg["device_token"].(string)
	assert.Equal(t, "Front counter", reg["device"].(map[string]any)["name"])
	status, _ = p.do(http.MethodPost, "/devices/register", map[string]any{"code": code["code"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a code registers one device")

	// A cashier with a PIN; the owner sets one too.
	cashier := e.user("cashier@example.com", true)
	_, err := e.owner.Exec(ctx, `INSERT INTO store_members (store_id, user_id, kind, role_key, status) VALUES ($1, $2, 'staff', 'pos_staff', 'active')`,
		e.storeID, cashier)
	require.NoError(t, err)
	status, out := e.do(own, http.MethodPut, e.store("/pos/pins/"+cashier.String()), map[string]any{"pin": "1234"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a run like 1234 is refused: %v", out)
	status, out = e.do(own, http.MethodPut, e.store("/pos/pins/"+cashier.String()), map[string]any{"pin": "4826"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, out = e.do(own, http.MethodPut, e.store("/pos/pins/"+e.ownerID.String()), map[string]any{"pin": "9157"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)

	status, list := p.do(http.MethodGet, "/staff", nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 2)
	status, _ = p.do(http.MethodGet, "/catalog", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "not signed in")
	status, _ = p.do(http.MethodPost, "/session", map[string]any{"user_id": cashier, "pin": "0000"})
	assert.Equal(t, http.StatusUnauthorized, status, "wrong PIN")
	p.signIn(cashier, "4826")

	// Shift, catalog, price.
	status, sh := p.do(http.MethodPost, "/shifts", map[string]any{"opening_float": "100.00"})
	require.Equal(t, http.StatusCreated, status, "%v", sh)
	status, cat := p.do(http.MethodGet, "/catalog", nil)
	require.Equal(t, http.StatusOK, status, "%v", cat)
	require.Len(t, cat["products"], 1)
	v0 := cat["products"].([]any)[0].(map[string]any)["variants"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 10, v0["available"])
	status, pr := p.do(http.MethodPost, "/carts/price", map[string]any{"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 2}}})
	require.Equal(t, http.StatusOK, status, "%v", pr)
	assert.Equal(t, "50.00", pr["total"])

	// A cash sale with change; the same sale sent again makes nothing new.
	sale := map[string]any{"idempotency_key": "sale-0001-abcd", "lines": []any{map[string]any{"variant_id": st.variant, "quantity": 2}},
		"tenders": []any{map[string]any{"method": "cash", "amount": "50.00", "received": "60.00"}}}
	status, res := p.do(http.MethodPost, "/orders", sale)
	require.Equal(t, http.StatusCreated, status, "%v", res)
	assert.Equal(t, "10.00", res["change"])
	orderID := res["order_id"].(string)
	status, again := p.do(http.MethodPost, "/orders", sale)
	require.Equal(t, http.StatusOK, status, "%v", again)
	assert.Equal(t, orderID, again["order_id"])
	assert.Equal(t, true, again["duplicate"])
	o := e.order(orderID)
	assert.Equal(t, "pos", o["source"])
	assert.Equal(t, "paid", o["financial_status"])
	assert.Equal(t, "fulfilled", o["fulfillment_status"], "handed over at the till")
	avail, committed := e.levels(st.item, st.location)
	assert.Equal(t, 8, avail)
	assert.Equal(t, 0, committed)

	// Till powers: a discount needs pos.discount_apply.
	status, out = p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "sale-0002-abcd",
		"lines":   []any{map[string]any{"variant_id": st.variant, "quantity": 1, "discount": map[string]any{"type": "percentage", "value": "10"}}},
		"tenders": []any{map[string]any{"method": "cash", "amount": "22.50"}}})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	// Split tender: card on the terminal and cash.
	status, res = p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "sale-0003-abcd",
		"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}},
		"tenders": []any{map[string]any{"method": "card_present", "amount": "10.00", "reference": "APPR42"},
			map[string]any{"method": "cash", "amount": "15.00", "received": "15.00"}}})
	require.Equal(t, http.StatusCreated, status, "%v", res)
	status, out = p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "sale-0004-abcd",
		"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}}, "tenders": []any{map[string]any{"method": "cash", "amount": "20.00"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "payments must add up: %v", out)

	// Offline: three sales, one beyond the stock here, one that can't be made.
	batch := []any{
		map[string]any{"idempotency_key": "offline-0001-ab", "lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}},
			"tenders": []any{map[string]any{"method": "cash", "amount": "24.00"}}, "processed_at": "2026-11-29T09:00:00Z"},
		map[string]any{"idempotency_key": "offline-0002-ab", "lines": []any{map[string]any{"variant_id": st.variant, "quantity": 9}},
			"tenders": []any{map[string]any{"method": "card_present", "amount": "225.00"}}},
		map[string]any{"idempotency_key": "offline-0003-ab", "lines": []any{map[string]any{"variant_id": uuid.New(), "quantity": 1}},
			"tenders": []any{map[string]any{"method": "cash", "amount": "5.00"}}},
	}
	status, sync := p.do(http.MethodPost, "/offline-sales/batch", map[string]any{"sales": batch})
	require.Equal(t, http.StatusOK, status, "%v", sync)
	results := sync["results"].([]any)
	require.Len(t, results, 3)
	assert.Equal(t, "created", results[0].(map[string]any)["status"])
	assert.Equal(t, "created", results[1].(map[string]any)["status"])
	assert.Equal(t, true, results[1].(map[string]any)["sale"].(map[string]any)["short"])
	assert.Equal(t, "failed", results[2].(map[string]any)["status"])
	// Priced on the device for 24.00: recorded as paid, the difference left on the order.
	off := e.order(results[0].(map[string]any)["sale"].(map[string]any)["order_id"].(string))
	assert.Equal(t, "partially_paid", off["financial_status"])
	assert.Equal(t, "24.00", off["total_received"])
	avail, _ = e.levels(st.item, st.location)
	assert.Equal(t, -3, avail, "7 left, 1 + 9 sold offline")
	status, sync = p.do(http.MethodPost, "/offline-sales/batch", map[string]any{"sales": batch[:2]})
	require.Equal(t, http.StatusOK, status)
	for _, r := range sync["results"].([]any) {
		assert.Equal(t, "duplicate", r.(map[string]any)["status"], "each sale is recorded once")
	}
	avail, _ = e.levels(st.item, st.location)
	assert.Equal(t, -3, avail)
	status, failed := e.do(own, http.MethodGet, e.store("/pos/offline-sales"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, failed["data"], 1)

	// The receipt.
	status, rc := p.do(http.MethodGet, "/orders/"+orderID+"/receipt", nil)
	require.Equal(t, http.StatusOK, status, "%v", rc)
	assert.Equal(t, "60.00", rc["cash_received"])
	assert.Equal(t, "10.00", rc["change"])
	assert.Equal(t, "cashier", rc["staff"])
	assert.NotEmpty(t, rc["qr"])
	status, _ = p.do(http.MethodPost, "/orders/"+orderID+"/receipt/send", map[string]any{"email": "buyer@example.com"})
	assert.Equal(t, http.StatusNoContent, status)

	// Returns and cash need the owner's powers: the owner signs in.
	status, _ = p.do(http.MethodPost, "/orders/"+orderID+"/returns", map[string]any{})
	assert.Equal(t, http.StatusForbidden, status, "the cashier can't refund")
	p.signIn(e.ownerID, "9157")
	line := o["lines"].([]any)[0].(map[string]any)["id"]
	status, ret := p.do(http.MethodPost, "/orders/"+orderID+"/returns", map[string]any{"method": "cash", "restock": true,
		"lines": []any{map[string]any{"line_id": line, "quantity": 1}}})
	require.Equal(t, http.StatusOK, status, "%v", ret)
	assert.Equal(t, "25.00", ret["total_refunded"])
	avail, _ = e.levels(st.item, st.location)
	assert.Equal(t, -2, avail, "restocked at the till's location")
	status, mv := p.do(http.MethodPost, "/shifts/current/cash", map[string]any{"kind": "out", "amount": "20.00", "reason": "Bank deposit"})
	require.Equal(t, http.StatusOK, status, "%v", mv)

	// Close: float 100 + cash sales 50 + 15 + 24 − refund 25 − out 20 = 144.
	status, z := p.do(http.MethodPost, "/shifts/current/close", map[string]any{"counted_cash": "143.00", "notes": "One riyal short"})
	require.Equal(t, http.StatusOK, status, "%v", z)
	assert.Equal(t, "144.00", z["expected_cash"])
	assert.Equal(t, "-1.00", z["variance"])
	assert.EqualValues(t, 4, z["orders"])
	assert.Equal(t, "89.00", z["by_tender"].(map[string]any)["cash"])
	assert.Equal(t, "235.00", z["by_tender"].(map[string]any)["card_present"])
	assert.Equal(t, "25.00", z["refunds"])
	status, _ = p.do(http.MethodPost, "/orders", sale)
	assert.Equal(t, http.StatusOK, status, "a duplicate needs no open shift")

	// Admin: the shift report, the device, revoking it.
	status, shifts := e.do(own, http.MethodGet, e.store("/pos/shifts"), nil)
	require.Equal(t, http.StatusOK, status, "%v", shifts)
	require.Len(t, shifts["data"], 1)
	status, devs := e.do(own, http.MethodGet, e.store("/pos/devices"), nil)
	require.Equal(t, http.StatusOK, status)
	dev := devs["data"].([]any)[0].(map[string]any)
	status, _ = e.do(own, http.MethodPost, e.store("/pos/devices/"+dev["id"].(string)+"/revoke"), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _ = p.do(http.MethodGet, "/me", nil)
	assert.Equal(t, http.StatusUnauthorized, status, "a revoked device is out")
	for _, a := range []string{"pos.device_registered", "pos.signed_in", "pos.shift_opened", "pos.sale", "pos.offline_sale", "pos.cash_out",
		"pos.shift_closed", "pos.device_revoked"} {
		assert.Positive(t, e.auditCount(a), a)
	}
}

// A gift card pays part of a till sale; its balance is checked as it sells.
func TestPOSGiftCard(t *testing.T) {
	e := newEnv(t)
	own := plain(e.ownerID)
	st := e.stocked("Mug", "25.00", 5)
	e.setFeature("gift_cards", ptrBool(true), nil)
	status, card := e.do(own, http.MethodPost, e.store("/gift-cards"), map[string]any{"value": "30.00", "code": "POS-CARD-2026"})
	require.Equal(t, http.StatusCreated, status, "%v", card)

	status, code := e.do(own, http.MethodPost, e.store("/pos/pairing-codes"), map[string]any{"location_id": st.location, "name": "Till"})
	require.Equal(t, http.StatusCreated, status, "%v", code)
	p := &till{e: e}
	status, reg := p.do(http.MethodPost, "/devices/register", map[string]any{"code": code["code"]})
	require.Equal(t, http.StatusCreated, status, "%v", reg)
	p.device = reg["device_token"].(string)
	status, _ = e.do(own, http.MethodPut, e.store("/pos/pins/"+e.ownerID.String()), map[string]any{"pin": "5820"})
	require.Equal(t, http.StatusNoContent, status)
	p.signIn(e.ownerID, "5820")
	status, _ = p.do(http.MethodPost, "/shifts", map[string]any{"opening_float": "0"})
	require.Equal(t, http.StatusCreated, status)

	line := []any{map[string]any{"variant_id": st.variant, "quantity": 1}}
	status, res := p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "gift-sale-0001", "lines": line,
		"tenders": []any{map[string]any{"method": "gift_card", "amount": "20.00", "code": "pos-card-2026"},
			map[string]any{"method": "cash", "amount": "5.00"}}})
	require.Equal(t, http.StatusCreated, status, "%v", res)
	o := e.order(res["order_id"].(string))
	assert.Equal(t, "paid", o["financial_status"])
	var refs []string
	for _, tx := range o["transactions"].([]any) {
		if ref, ok := tx.(map[string]any)["gateway_ref"].(string); ok {
			refs = append(refs, ref)
		}
	}
	assert.Contains(t, refs, "•••• 2026", "the card's last 4 digits on the payment")
	status, after := e.do(own, http.MethodGet, e.store("/gift-cards/"+card["id"].(string)), nil)
	require.Equal(t, http.StatusOK, status)
	assert.EqualValues(t, 1000, after["balance"], "30.00 − 20.00, in minor units")

	// Not enough left, an unknown card: refused, nothing sold.
	status, out := p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "gift-sale-0002", "lines": line,
		"tenders": []any{map[string]any{"method": "gift_card", "amount": "25.00", "code": "POS-CARD-2026"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = p.do(http.MethodPost, "/orders", map[string]any{"idempotency_key": "gift-sale-0003", "lines": line,
		"tenders": []any{map[string]any{"method": "gift_card", "amount": "25.00", "code": "NOPE-NOPE-0000"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	avail, _ := e.levels(st.item, st.location)
	assert.Equal(t, 4, avail, "only the first sale took stock")
}
