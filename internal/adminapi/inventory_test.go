package adminapi

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) location(name string) string {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/locations"), map[string]any{"name": name, "fulfils_online_orders": true,
		"address": map[string]any{"city": "Doha", "country_code": "qa", "extra": map[string]string{"zone": "66", "street": "950", "building": "12"}}})
	require.Equal(e.t, http.StatusCreated, status, "%v", out)
	return out["id"].(string)
}

// doKey sends a request with an Idempotency-Key.
func (e *env) doKey(a as, method, path, key string, body any) (int, map[string]any, http.Header) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-User", a.user.String())
	req.Header.Set("X-Test-AMR", a.amr)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

func (e *env) itemOf(product map[string]any, i int) string {
	e.t.Helper()
	id, _ := product["variants"].([]any)[i].(map[string]any)["inventory_item_id"].(string)
	require.NotEmpty(e.t, id, "variants get an inventory item")
	return id
}

func (e *env) available(item, loc string) int {
	e.t.Helper()
	var n int
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT available FROM inventory_levels WHERE inventory_item_id = $1 AND location_id = $2`,
		item, loc).Scan(&n))
	return n
}

func (e *env) adjust(key string, changes ...map[string]any) (int, map[string]any) {
	status, out, _ := e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory/adjust"), key, map[string]any{"changes": changes})
	return status, out
}

func TestInventoryAdjustAndList(t *testing.T) {
	e := newEnv(t)
	doha, lusail := e.location("Doha"), e.location("Lusail")
	p := e.createProduct(tshirt("Stock Tee"))
	item := e.itemOf(p, 0)
	var levels int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM inventory_levels WHERE inventory_item_id = $1`, item).Scan(&levels))
	assert.Equal(t, 2, levels, "new variants get a level at every active location")

	// Adjustments need an idempotency key, and replay safely.
	status, out := e.adjust("", map[string]any{"inventory_item_id": item, "location_id": doha, "state": "available", "set": 10})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	body := map[string]any{"inventory_item_id": item, "location_id": doha, "state": "available", "delta": 5, "reason": "received"}
	status, out = e.adjust("k1", body)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _, hdr := e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory/adjust"), "k1", map[string]any{"changes": []any{body}})
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "true", hdr.Get("Idempotent-Replayed"))
	assert.Equal(t, 5, e.available(item, doha), "the retry did not apply twice")
	status, out = e.adjust("k1", map[string]any{"inventory_item_id": item, "location_id": doha, "state": "available", "delta": 7})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "same key, different request: %v", out)

	// Oversell guard on manual corrections.
	status, out = e.adjust("k2", map[string]any{"inventory_item_id": item, "location_id": doha, "state": "available", "delta": -6})
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "insufficient_inventory", out["code"])
	// Committed can't be adjusted by hand.
	status, _ = e.adjust("k3", map[string]any{"inventory_item_id": item, "location_id": doha, "state": "committed", "delta": 1})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// Move available -> damaged.
	status, out, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory/move"), "m1", map[string]any{"inventory_item_id": item,
		"location_id": doha, "from_state": "available", "to_state": "damaged", "qty": 2})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, 3, e.available(item, doha))

	// List: per location and totals; low/out of stock filters.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/inventory?location_id="+doha+"&q=stock"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	rows := out["data"].([]any)
	require.Len(t, rows, 4, "one row per variant")
	first := rows[0].(map[string]any)
	assert.Equal(t, float64(3), first["available"])
	assert.Equal(t, float64(5), first["on_hand"], "on hand includes damaged")
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/inventory?out_of_stock=true"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 3, "the other three variants have nothing")
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/inventory?low_stock=true"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 4, "3 is at or below the default threshold of 5")

	// History shows who did what.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/inventory/items/"+item+"/history"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"], 3, "received + two movement rows")

	// Per-item levels for the product editor.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/inventory/levels?item_ids="+item), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, out["data"].(map[string]any)[item], 2)

	// Location-scoped staff only see and adjust their location.
	staff := e.addStaff("doha@example.com", map[string]any{"permissions": []string{"inventory.view", "inventory.adjust"}, "location_ids": []string{doha}})
	status, out = e.do(plain(staff), http.MethodGet, e.store("/locations"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 1)
	status, _, _ = e.doKey(plain(staff), http.MethodPost, e.store("/inventory/adjust"), "s1", map[string]any{"changes": []any{
		map[string]any{"inventory_item_id": item, "location_id": lusail, "state": "available", "delta": 1}}})
	assert.Equal(t, http.StatusForbidden, status)
	status, _ = e.do(plain(staff), http.MethodGet, e.store("/inventory?location_id="+lusail), nil)
	assert.Equal(t, http.StatusForbidden, status)

	// CSV export round trip of the header.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/inventory/export"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), "\ufeff"))).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, "SKU", recs[0][0])
	assert.Len(t, recs, 1+4*2, "4 variants x 2 locations")
}

func TestLocations(t *testing.T) {
	e := newEnv(t)
	main := e.location("Main")
	second := e.location("Second")
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/locations"), map[string]any{"name": "Main"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "duplicate name: %v", out)

	p := e.createProduct(tshirt("Loc Tee"))
	item := e.itemOf(p, 0)
	status, out = e.adjust("a", map[string]any{"inventory_item_id": item, "location_id": second, "state": "available", "set": 4})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/locations/"+second), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["stocked_items"])
	assert.Equal(t, float64(4), out["on_hand"])
	assert.Equal(t, "66", out["address"].(map[string]any)["extra"].(map[string]any)["zone"], "country address format")
	// A started address must be complete for its country (Qatar: zone, street, building).
	status, out = e.do(plain(e.ownerID), http.MethodPatch, e.store("/locations/"+second), map[string]any{"name": "Second",
		"address": map[string]any{"country_code": "QA", "city": "Doha"}, "version": out["version"]})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(plain(e.ownerID), http.MethodDelete, e.store("/locations/"+second), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "has stock: %v", out)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/locations/"+second+"/deactivate"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, false, out["is_active"])
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/locations/"+main+"/deactivate"), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "last active location: %v", out)
	third := e.location("Empty")
	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/locations/"+third), nil)
	assert.Equal(t, http.StatusNoContent, status, "empty locations can be deleted")

	// Plan limit (Grow: 5 active locations).
	for _, n := range []string{"L3", "L4", "L5", "L6"} {
		e.location(n)
	}
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/locations"), map[string]any{"name": "L7"})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	assert.Equal(t, "plan_limit_locations", out["code"])
}

func TestTransferFlow(t *testing.T) {
	e := newEnv(t)
	from, to := e.location("Warehouse"), e.location("Shop")
	p := e.createProduct(tshirt("Moving Tee"))
	item := e.itemOf(p, 0)
	e.adjust("seed", map[string]any{"inventory_item_id": item, "location_id": from, "state": "available", "set": 10})

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers"), map[string]any{"origin_location_id": from,
		"destination_location_id": to, "lines": []any{map[string]any{"inventory_item_id": item, "qty": 6}}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	id := out["id"].(string)
	assert.Equal(t, "#T1001", out["name"])
	status, out, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers/"+id+"/ship"), "ship", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "in_transit", out["status"])
	assert.Equal(t, 4, e.available(item, from))
	line := out["lines"].([]any)[0].(map[string]any)["id"].(string)

	status, out, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers/"+id+"/receive"), "r1",
		map[string]any{"lines": []any{map[string]any{"line_id": line, "accepted": 3, "rejected": 1}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "partially_received", out["status"])
	assert.Equal(t, 3, e.available(item, to))
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers/"+id+"/cancel"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, 6, e.available(item, from), "the 2 not received go back")
	var incoming, damaged int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT incoming, damaged FROM inventory_levels WHERE inventory_item_id = $1 AND location_id = $2`,
		item, to).Scan(&incoming, &damaged))
	assert.Equal(t, 0, incoming)
	assert.Equal(t, 1, damaged, "rejected units are booked as damaged")

	// Shipping more than available fails and changes nothing.
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers"), map[string]any{"origin_location_id": from,
		"destination_location_id": to, "lines": []any{map[string]any{"inventory_item_id": item, "qty": 60}}})
	require.Equal(t, http.StatusCreated, status)
	status, _, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/inventory-transfers/"+out["id"].(string)+"/ship"), "ship2", nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, 6, e.available(item, from))
}

func TestPurchaseOrderFlow(t *testing.T) {
	e := newEnv(t)
	loc := e.location("Warehouse")
	p := e.createProduct(tshirt("Bought Tee")) // variant 0 cost 4.00
	item := e.itemOf(p, 0)
	e.adjust("seed", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 10})

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/suppliers"), map[string]any{"name": "Gulf Textiles",
		"contact": map[string]any{"email": "sales@gulf.example"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	sup := out["id"].(string)
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/purchase-orders"), map[string]any{"supplier_id": sup,
		"destination_location_id": loc, "shipping_cost": "15.00", "lines": []any{map[string]any{"inventory_item_id": item, "qty": 10, "cost": "6.00"}}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	id := out["id"].(string)
	assert.Equal(t, "#PO1001", out["name"])
	assert.Equal(t, "75.00", out["total"])

	status, out, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/purchase-orders/"+id+"/order"), "o1", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var incoming int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT incoming FROM inventory_levels WHERE inventory_item_id = $1 AND location_id = $2`, item, loc).Scan(&incoming))
	assert.Equal(t, 10, incoming)

	line := out["lines"].([]any)[0].(map[string]any)["id"].(string)
	status, out, _ = e.doKey(plain(e.ownerID), http.MethodPost, e.store("/purchase-orders/"+id+"/receive"), "r1",
		map[string]any{"update_cost": true, "lines": []any{map[string]any{"line_id": line, "accepted": 10}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "received", out["status"])
	assert.Equal(t, 20, e.available(item, loc))
	prod, _ := e.getProduct(p["id"].(string))
	assert.Equal(t, "5.00", prod["variants"].([]any)[0].(map[string]any)["cost"], "(4.00 x 10 + 6.00 x 10) / 20")

	status, _ = e.do(plain(e.ownerID), http.MethodDelete, e.store("/suppliers/"+sup), nil)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "suppliers with orders stay")
}

func TestStockCount(t *testing.T) {
	e := newEnv(t)
	loc := e.location("Shop")
	b := tshirt("Counted Tee")
	b["variants"].([]map[string]any)[0]["barcode"] = "6291000000017"
	p := e.createProduct(b)
	item := e.itemOf(p, 0)
	e.adjust("seed", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 10})

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/stock-counts"), map[string]any{"location_id": loc, "name": "Monthly"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	id := out["id"].(string)
	assert.Equal(t, float64(4), out["lines_count"])
	for range 7 {
		status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/stock-counts/"+id+"/scan"), map[string]any{"code": "6291000000017"})
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	assert.Equal(t, float64(7), out["counted"])
	assert.Equal(t, float64(-3), out["variance"])
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/stock-counts/"+id+"/scan"), map[string]any{"code": "nope"})
	assert.Equal(t, http.StatusNotFound, status)

	// A sale during the count: applying the variance keeps it.
	e.adjust("sale", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "delta": -1, "reason": "other"})
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/stock-counts/"+id+"/apply"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "applied", out["status"])
	assert.Equal(t, 6, e.available(item, loc), "10 - 1 sold + (7 - 10) variance")
	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/stock-counts/"+id+"/scan"), map[string]any{"code": "6291000000017"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "closed counts don't change")
}

func TestDeletingVariantsKeepsLedgerHonest(t *testing.T) {
	e := newEnv(t)
	loc := e.location("Shop")
	p := e.createProduct(tshirt("Short Lived"))
	item := e.itemOf(p, 3)
	e.adjust("seed", map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "set": 4})
	// Drop the last variant from the product.
	b := tshirt("Short Lived")
	b["version"] = p["version"]
	for i, v := range b["variants"].([]map[string]any)[:3] {
		v["id"] = p["variants"].([]any)[i].(map[string]any)["id"]
	}
	b["variants"] = b["variants"].([]map[string]any)[:3]
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/products/"+p["id"].(string)), b)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM inventory_items WHERE id = $1`, item).Scan(&n))
	assert.Zero(t, n)
	var sum int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT coalesce(sum(delta), 0) FROM inventory_adjustments WHERE inventory_item_id = $1`, item).Scan(&sum))
	assert.Zero(t, sum, "stock was written off in the ledger before the item went away")
}
