package adminapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Dukkan (themes/dukkan): every template renders in English and Arabic with
// no Liquid errors or missing strings, and its own parts work on real data:
// the search bar and menu row, key specs on cards from specs.table, the
// compare tick and its view, the product tabs (specs, box contents,
// warranty) that hide when empty, the deal badge from a compare-at price,
// the payment row from enabled providers, no installments line without a
// pay-later provider.
func TestStorefrontRendersDukkan(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	stock := []map[string]any{{"location_id": e.location("Warehouse"), "available": 30}}

	earbuds := e.createProduct(map[string]any{
		"title": "Noise-Cancelling Earbuds", "status": "active", "vendor": "Sonic", "product_type": "Audio",
		"body_html": "<p>Quiet when you want it.</p>",
		"variants":  []map[string]any{{"price": "299.00", "compare_at_price": "349.00", "inventory_quantities": stock}},
	})
	cable := e.createProduct(map[string]any{
		"title": "Braided USB-C Cable", "status": "active", "vendor": "Volt", "product_type": "Charging",
		"variants": []map[string]any{{"price": "39.00", "inventory_quantities": stock}},
	})
	status, out := e.do(owner, http.MethodPut, e.store("/metafields"), map[string]any{"owner_type": "product", "owner_id": earbuds["id"], "metafields": []map[string]any{
		{"namespace": "specs", "key": "table", "type": "multi_line_text", "value": "Battery: 8 h (32 h with case)\nBluetooth: 5.3\nWater resistance: IPX4\nNoise cancelling: Active"},
		{"namespace": "specs", "key": "in_box", "type": "multi_line_text", "value": "Earbuds\nCharging case\nUSB-C cable"},
		{"namespace": "specs", "key": "warranty", "type": "single_line_text", "value": "1 year"},
	}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, col := e.do(owner, http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": "Audio", "published": true})
	require.Equal(t, http.StatusCreated, status, "%v", col)
	status, out = e.do(owner, http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_to_collections", "ids": []any{earbuds["id"], cable["id"]}, "collection_ids": []string{col["id"].(string)}})
	require.Equal(t, http.StatusOK, status, "%v", out)

	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "dukkan"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	assert.Equal(t, "Dukkan", th["name"])
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+th["id"].(string)+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/locales"), map[string]any{"locale": "ar"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPatch, e.store("/locales/ar"), map[string]any{"published": true})
	require.Equal(t, http.StatusNoContent, status, "%v", out)

	s := e.storefront()
	clean := func(path, body string) {
		t.Helper()
		assert.NotContains(t, body, "Liquid error", path)
		assert.NotContains(t, body, "translation missing", path)
		assert.NotContains(t, body, "dukkan.", path, "every Dukkan string is translated")
	}

	// Home: search bar, menu row, cards with key specs and the compare tick.
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status, home)
	clean("/", home)
	assert.Contains(t, home, `class="header__search"`)
	assert.Contains(t, home, `id="HeaderSearchBar"`)
	assert.Contains(t, home, `header__megabar`)
	assert.Contains(t, home, "Audio favourites")
	assert.Contains(t, home, `<dt>Battery</dt><dd>8 h (32 h with case)</dd>`, "key specs from specs.table")
	assert.NotContains(t, home, `<dt>Noise cancelling</dt>`, "cards show the first three specs only")
	assert.Contains(t, home, `data-compare-toggle data-url="/products/noise-cancelling-earbuds"`)
	assert.NotContains(t, home, `data-compare-toggle data-url="/products/braided-usb-c-cable"`, "no specs, nothing to compare")
	assert.Contains(t, home, `class="badge badge--sale"`, "a compare-at price shows the deal badge")
	assert.Contains(t, home, `class="compare-tray scheme-3" data-compare-tray hidden`)
	assert.Contains(t, home, "Delivery across Qatar")

	// Product page: tabs from the metafields, installments only with pay later.
	status, prod := s.page("/products/noise-cancelling-earbuds")
	require.Equal(t, http.StatusOK, status)
	clean("product", prod)
	assert.Contains(t, prod, `<tab-set class="tabs" data-tabs>`)
	assert.Contains(t, prod, `<th scope="row" dir="auto">Water resistance</th><td dir="auto">IPX4</td>`, "each cell keeps its own text direction")
	assert.Contains(t, prod, "Charging case")
	assert.Contains(t, prod, "Warranty: 1 year")
	assert.Contains(t, prod, `data-tab-btn="overview"`)
	assert.NotContains(t, prod, `class="installments"`, "no pay-later provider: no installments line")
	assert.Contains(t, prod, `class="product__compare"`)
	status, plainProd := s.page("/products/braided-usb-c-cable")
	require.Equal(t, http.StatusOK, status)
	clean("product without specs", plainProd)
	assert.NotContains(t, plainProd, `data-tab-btn="specs"`, "no specs: no Specs tab")
	assert.NotContains(t, plainProd, `<tab-set`, "nothing at all: no tabs")

	// The compare view: no layout, every spec row and the warranty.
	status, cmp := s.page("/products/noise-cancelling-earbuds?view=compare")
	require.Equal(t, http.StatusOK, status)
	clean("compare view", cmp)
	assert.NotContains(t, cmp, "<html")
	assert.Contains(t, cmp, "data-compare-item")
	assert.Contains(t, cmp, `<dt>Noise cancelling</dt><dd dir="auto">Active</dd>`)
	assert.Contains(t, cmp, `<dt>Warranty</dt><dd>1 year</dd>`)

	// Collection, list, search, blog, 404, cart.
	status, coll := s.page("/collections/audio")
	require.Equal(t, http.StatusOK, status)
	clean("collection", coll)
	assert.Contains(t, coll, "grid--4")
	for _, path := range []string{"/collections", "/search?q=earbuds", "/no/such/page", "/blogs/news", "/pages/contact"} {
		_, body := s.page(path)
		clean(path, body)
	}
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variantID(cable, 0), "quantity": 2})
	_, cart := s.page("/cart")
	clean("cart", cart)
	assert.Contains(t, cart, "Braided USB-C Cable")

	// Arabic: rtl, Arabic strings and template text.
	for _, path := range []string{"/ar", "/ar/products/noise-cancelling-earbuds", "/ar/products/braided-usb-c-cable", "/ar/collections/audio", "/ar/cart", "/ar/search?q=earbuds", "/ar/products/noise-cancelling-earbuds?view=compare"} {
		status, body := s.page(path)
		require.Equal(t, http.StatusOK, status, path)
		clean(path, body)
	}
	_, ar := s.page("/ar")
	assert.Contains(t, ar, `<html lang="ar" dir="rtl"`)
	assert.Contains(t, ar, "المفضلة في الصوتيات", "template text comes in Arabic")
	assert.Contains(t, ar, "قارن")
	_, arProd := s.page("/ar/products/noise-cancelling-earbuds")
	assert.Contains(t, arProd, "المواصفات")
	assert.Contains(t, arProd, "محتويات العلبة")
}
