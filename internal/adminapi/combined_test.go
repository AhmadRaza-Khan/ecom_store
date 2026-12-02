package adminapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Combined listings (specs-v2/64): separate products shown as one family.

func sized(title, handle string) map[string]any {
	return map[string]any{"title": title, "handle": handle, "status": "active",
		"options":  []map[string]any{{"name": "Size", "values": []map[string]any{{"value": "S"}, {"value": "M"}}}},
		"variants": []map[string]any{{"options": []string{"S"}, "price": "300"}, {"options": []string{"M"}, "price": "320"}}}
}

func TestCombinedListings(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	own := plain(e.ownerID)
	parent := e.createProduct(sized("Linen abaya", "linen-abaya"))
	black := e.createProduct(sized("Linen abaya – Black", "linen-abaya-black"))
	navy := e.createProduct(sized("Linen abaya – Navy", "linen-abaya-navy"))
	other := e.createProduct(tshirt("Tee")) // has its own Color option
	pid := parent["id"].(string)

	put := func(id string, body map[string]any) (int, map[string]any) {
		return e.do(own, http.MethodPut, e.store("/products/"+id+"/combined-listing"), body)
	}
	family := map[string]any{"option_name": "Color", "children": []any{
		map[string]any{"product_id": black["id"], "option_value": "Black", "swatch_color": "#111111"},
		map[string]any{"product_id": navy["id"], "option_value": "Navy", "swatch_color": "#1f2a44"}}}

	// Validation.
	status, out := put(pid, map[string]any{"option_name": "Color", "children": []any{map[string]any{"product_id": other["id"], "option_value": "Red"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a child with its own Color option: %v", out)
	status, out = put(pid, map[string]any{"option_name": "Color", "children": []any{
		map[string]any{"product_id": black["id"], "option_value": "Black"}, map[string]any{"product_id": navy["id"], "option_value": "black"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "values must differ: %v", out)
	status, out = put(pid, map[string]any{"option_name": "Color", "children": []any{map[string]any{"product_id": pid, "option_value": "Self"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	status, out = put(pid, family)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "parent", out["role"])
	require.Len(t, out["children"], 2)
	status, out = e.do(own, http.MethodGet, e.store("/products/"+black["id"].(string)+"/combined-listing"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, "child", out["role"])
	assert.Equal(t, pid, out["parent_product_id"])
	got, _ := e.getProduct(black["id"].(string))
	assert.Equal(t, "child", got["combined_listing_role"])

	// A child can't join a second family, nor lead one.
	other2 := e.createProduct(sized("Other abaya", "other-abaya"))
	status, out = put(other2["id"].(string), map[string]any{"option_name": "Color", "children": []any{map[string]any{"product_id": black["id"], "option_value": "Black"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = put(black["id"].(string), map[string]any{"option_name": "Color", "children": []any{map[string]any{"product_id": other2["id"], "option_value": "X"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// Storefront: the parent's page sends to a child; a child's page shows
	// the family; the section API (no full reload) carries it too.
	s := e.storefront()
	res, _ := s.do(http.MethodGet, "/products/linen-abaya", "", nil)
	assert.Equal(t, http.StatusFound, res.StatusCode)
	assert.Equal(t, "/products/linen-abaya-black", res.Header.Get("Location"))
	status, body := s.page("/products/linen-abaya-black")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "<combined-listing")
	assert.Contains(t, body, `href="/products/linen-abaya-navy"`)
	assert.Contains(t, body, `aria-current="page"`)
	status, body = s.page("/products/linen-abaya-navy?section_id=template--main")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `href="/products/linen-abaya-black"`)
	assert.Contains(t, body, "Navy")

	// The parent can't be bought.
	var parentVariant string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT id::text FROM variants WHERE product_id = $1 LIMIT 1`, pid).Scan(&parentVariant))
	status, _ = s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": parentVariant, "quantity": 1})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// Collections: each product, or one card per family (never the parent).
	status, col := e.do(own, http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": "Abayas", "published": true,
		"product_ids": []any{pid, black["id"], navy["id"]}})
	require.Equal(t, http.StatusCreated, status, "%v", col)
	_, body = s.page("/collections/" + col["handle"].(string))
	assert.Contains(t, body, "/products/linen-abaya-black")
	assert.Contains(t, body, "/products/linen-abaya-navy\"", "each child has its card")
	assert.NotContains(t, body, `href="/products/linen-abaya"`, "the parent isn't listed")
	status, _ = e.do(own, http.MethodPut, e.store("/collections/"+col["id"].(string)+"/combined-display"), map[string]any{"combined_display": "family"})
	require.Equal(t, http.StatusOK, status)
	_, body = s.page("/collections/" + col["handle"].(string))
	assert.Equal(t, 1, strings.Count(body, "Linen abaya – Navy</"), "Navy shows only as a swatch now")
	assert.Contains(t, body, "card__family", "the family's swatches are on the card")

	status, out = e.do(own, http.MethodPut, e.store("/search/combined-display"), map[string]any{"search_display": "family"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, rep := e.do(own, http.MethodGet, e.store("/analytics/reports/sales_by_family"), nil)
	assert.Equal(t, http.StatusOK, status, "%v", rep)

	// Breaking the family up.
	status, _ = e.do(own, http.MethodDelete, e.store("/products/"+pid+"/combined-listing"), nil)
	require.Equal(t, http.StatusNoContent, status)
	got, _ = e.getProduct(black["id"].(string))
	assert.Nil(t, got["combined_listing_role"])
	res, _ = s.do(http.MethodGet, "/products/linen-abaya", "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
}
