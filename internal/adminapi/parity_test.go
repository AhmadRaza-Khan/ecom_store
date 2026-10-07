package adminapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Shopify's productCreate takes starting stock per location and the
// "track quantity" switch with the variants.
func TestProductCreateWithStock(t *testing.T) {
	e := newEnv(t)
	doha, lusail := e.location("Doha"), e.location("Lusail")
	body := tshirt("Stocked Tee")
	vs := body["variants"].([]map[string]any)
	vs[0]["inventory_quantities"] = []map[string]any{{"location_id": doha, "available": 5}, {"location_id": lusail, "available": 2}}
	vs[1]["inventory_tracked"] = false
	vs[2]["inventory_quantities"] = []map[string]any{{"location_id": doha, "available": 4}}
	p := e.createProduct(body)
	assert.Equal(t, 5, e.available(e.itemOf(p, 0), doha))
	assert.Equal(t, 2, e.available(e.itemOf(p, 0), lusail))
	assert.Equal(t, 4, e.available(e.itemOf(p, 2), doha))
	var tracked bool
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT tracked FROM inventory_items WHERE id = $1`, e.itemOf(p, 1)).Scan(&tracked))
	assert.False(t, tracked)

	// Products list: Shopify's inventory column counts tracked variants only.
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/products?q=stocked"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	row := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(3), row["tracked_variants"])
	assert.Equal(t, float64(11), row["total_inventory"])

	// Sorting by inventory pages with a numeric cursor.
	e.createProduct(tshirt("Empty Tee"))
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products?sort=-inventory&limit=1"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Stocked Tee", out["data"].([]any)[0].(map[string]any)["title"])
	cursor := out["page_info"].(map[string]any)["end_cursor"].(string)
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products?sort=-inventory&limit=1&after="+cursor), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "Empty Tee", out["data"].([]any)[0].(map[string]any)["title"])

	// Starting stock is an inventory change: products.edit alone isn't enough,
	// and location-scoped staff only stock their own location.
	editor := e.addStaff("editor@example.com", map[string]any{"permissions": []string{"products.view", "products.edit"}})
	body = tshirt("Editor Tee")
	body["variants"].([]map[string]any)[0]["inventory_quantities"] = []map[string]any{{"location_id": doha, "available": 1}}
	status, out = e.do(plain(editor), http.MethodPost, e.store("/products"), body)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	scoped := e.addStaff("doha@example.com", map[string]any{"permissions": []string{"products.view", "products.edit", "inventory.view", "inventory.adjust"},
		"location_ids": []string{doha}})
	body["variants"].([]map[string]any)[0]["inventory_quantities"] = []map[string]any{{"location_id": lusail, "available": 1}}
	status, out = e.do(plain(scoped), http.MethodPost, e.store("/products"), body)
	assert.Equal(t, http.StatusForbidden, status, "%v", out)

	body["variants"].([]map[string]any)[0]["inventory_quantities"] = []map[string]any{{"location_id": doha, "available": -1}}
	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/products"), body)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
}

func TestBulkCollections(t *testing.T) {
	e := newEnv(t)
	a, b := e.createProduct(tshirt("Bulk A")), e.createProduct(tshirt("Bulk B"))
	status, col := e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": "Picks"})
	require.Equal(t, http.StatusCreated, status, "%v", col)
	cid := col["id"].(string)

	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_to_collections", "ids": []any{a["id"], b["id"]}, "collection_ids": []string{cid}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, col = e.do(plain(e.ownerID), http.MethodGet, e.store("/collections/"+cid), nil)
	assert.Equal(t, float64(2), col["products_count"])

	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "remove_from_collections", "ids": []any{a["id"]}, "collection_ids": []string{cid}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, col = e.do(plain(e.ownerID), http.MethodGet, e.store("/collections/"+cid), nil)
	assert.Equal(t, float64(1), col["products_count"])

	// The collection filter on the index.
	status, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/products?collection_id="+cid), nil)
	require.Equal(t, http.StatusOK, status)
	require.Len(t, out["data"], 1)
	assert.Equal(t, "Bulk B", out["data"].([]any)[0].(map[string]any)["title"])

	status, _ = e.do(plain(e.ownerID), http.MethodPost, e.store("/products/bulk"), map[string]any{"action": "add_to_collections", "ids": []any{a["id"]}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "collections are required")
}

func TestSmartCollectionStockAndCategory(t *testing.T) {
	e := newEnv(t)
	_, err := e.owner.Exec(context.Background(), `INSERT INTO taxonomy_categories (id, parent_id, level, name_en, full_name_en) VALUES
		('zt-1', NULL, 1, 'Apparel', 'Apparel'), ('zt-1-2', 'zt-1', 2, 'Shirts', 'Apparel > Shirts') ON CONFLICT DO NOTHING`)
	require.NoError(t, err)
	doha := e.location("Doha")

	shirt := tshirt("Category Tee")
	shirt["category_id"] = "zt-1-2"
	shirt["variants"].([]map[string]any)[0]["inventory_quantities"] = []map[string]any{{"location_id": doha, "available": 2}}
	p := e.createProduct(shirt)
	e.createProduct(tshirt("Plain Tee"))

	// A parent category matches its subcategories.
	status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "Apparel", "rules": []map[string]any{{"column": "category", "relation": "equals", "condition": "zt-1"}}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, float64(1), out["products_count"])

	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "In stock", "rules": []map[string]any{{"column": "inventory_stock", "relation": "greater_than", "condition": "3"}}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	cid := out["id"].(string)
	assert.Equal(t, float64(0), out["products_count"], "2 in stock is not more than 3")

	// Receiving stock moves the product into the collection.
	status, out = e.adjust("stock-1", map[string]any{"inventory_item_id": e.itemOf(p, 0), "location_id": doha, "state": "available", "delta": 5, "reason": "received"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	_, out = e.do(plain(e.ownerID), http.MethodGet, e.store("/collections/"+cid), nil)
	assert.Equal(t, float64(1), out["products_count"])

	status, out = e.do(plain(e.ownerID), http.MethodPost, e.store("/collections"), map[string]any{
		"kind": "smart", "title": "Bad", "rules": []map[string]any{{"column": "inventory_stock", "relation": "contains", "condition": "x"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
}

func TestCustomerBulkActions(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	var ids []any
	for _, email := range []string{"a@example.com", "b@example.com"} {
		status, c := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"email": email, "tags": []string{"vip"}})
		require.Equal(t, http.StatusCreated, status, "%v", c)
		ids = append(ids, c["id"])
	}
	status, out := e.do(owner, http.MethodPost, e.store("/customers/bulk"), map[string]any{"action": "add_tags", "ids": ids, "tags": []string{"VIP", "Wholesale"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(2), out["updated"])
	_, c := e.do(owner, http.MethodGet, e.store("/customers/"+ids[0].(string)), nil)
	assert.ElementsMatch(t, []any{"vip", "Wholesale"}, c["tags"], "no case-duplicate of an existing tag")

	status, out = e.do(owner, http.MethodPost, e.store("/customers/bulk"), map[string]any{"action": "remove_tags", "ids": ids[:1], "tags": []string{"VIP"}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, c = e.do(owner, http.MethodGet, e.store("/customers/"+ids[0].(string)), nil)
	assert.ElementsMatch(t, []any{"Wholesale"}, c["tags"])

	// Customers with orders are skipped by bulk delete.
	_, err := e.owner.Exec(context.Background(), `UPDATE customers SET orders_count = 1 WHERE id = $1`, ids[1])
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPost, e.store("/customers/bulk"), map[string]any{"action": "delete", "ids": ids})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["updated"])
	assert.Equal(t, float64(1), out["skipped"])
	status, _ = e.do(owner, http.MethodGet, e.store("/customers/"+ids[0].(string)), nil)
	assert.Equal(t, http.StatusNotFound, status)

	viewer := e.addStaff("viewer@example.com", map[string]any{"permissions": []string{"customers.view", "customers.edit"}})
	status, _ = e.do(plain(viewer), http.MethodPost, e.store("/customers/bulk"), map[string]any{"action": "delete", "ids": ids[1:]})
	assert.Equal(t, http.StatusForbidden, status, "delete needs customers.delete")
}
