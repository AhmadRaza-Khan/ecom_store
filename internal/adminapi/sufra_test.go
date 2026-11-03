package adminapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Sufra (themes/sufra): every template renders in English and Arabic with
// no Liquid errors or missing strings, and its own parts work on real data:
// the menu, dietary labels from tags, quick add with the cart stepper, the
// phone cart bar, the special request note and the minimum order notice.
func TestStorefrontRendersSufra(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	stock := []map[string]any{{"location_id": e.location("Kitchen"), "available": 20}}

	kunafa := e.createProduct(map[string]any{
		"title": "Kunafa Tray", "status": "active", "vendor": "Sufra Kitchen", "product_type": "Trays",
		"tags":      []string{"Diet:Vegetarian", "diet:contains-nuts", "sweets"},
		"body_html": "<p>Crisp kataifi, soft cheese and orange-blossom syrup. Serves six.</p>",
		"variants":  []map[string]any{{"price": "85.00", "inventory_quantities": stock}},
	})
	cake := e.createProduct(map[string]any{
		"title": "Saffron Cake", "status": "active", "vendor": "Sufra Kitchen", "product_type": "Cakes",
		"tags":    []string{"diet:vegetarian"},
		"options": []map[string]any{{"name": "Size", "values": []map[string]any{{"value": "Small"}, {"value": "Large"}}}},
		"variants": []map[string]any{
			{"options": []string{"Small"}, "price": "60.00", "inventory_quantities": stock},
			{"options": []string{"Large"}, "price": "110.00", "inventory_quantities": stock},
		},
	})
	status, col := e.do(owner, http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": "Kitchen", "published": true})
	require.Equal(t, http.StatusCreated, status, "%v", col)
	status, out := e.do(owner, http.MethodPost, e.store("/products/bulk"), map[string]any{
		"action": "add_to_collections", "ids": []any{kunafa["id"], cake["id"]}, "collection_ids": []string{col["id"].(string)}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/pages"), map[string]any{"title": "Menu", "template_suffix": "menu", "visible": true})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	// Install Sufra from the library and publish it.
	status, lib := e.do(owner, http.MethodGet, e.store("/themes/library"), nil)
	require.Equal(t, http.StatusOK, status, "%v", lib)
	keys := []string{}
	for _, l := range lib["data"].([]any) {
		keys = append(keys, l.(map[string]any)["key"].(string))
	}
	assert.Equal(t, []string{"sahil", "anbar", "dukkan", "sufra"}, keys, "Sahil stays the default, first; then by name")
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sufra"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	assert.Equal(t, "Sufra", th["name"])
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+th["id"].(string)+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	// Arabic added with Sufra live: its sample text comes translated.
	status, out = e.do(stepped(e.ownerID), http.MethodPost, e.store("/locales"), map[string]any{"locale": "ar"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	status, out = e.do(stepped(e.ownerID), http.MethodPatch, e.store("/locales/ar"), map[string]any{"published": true})
	require.Equal(t, http.StatusNoContent, status, "%v", out)

	s := e.storefront()
	clean := func(path, body string) {
		t.Helper()
		assert.NotContains(t, body, "Liquid error", path)
		assert.NotContains(t, body, "translation missing", path)
		assert.NotContains(t, body, "sufra.", path, "every Sufra string is translated")
	}

	// Home: the menu with chips, rows with quick add, dietary labels, the
	// delivery pill and the persistent search.
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status, home)
	clean("/", home)
	assert.Contains(t, home, "Kunafa trays, fresh for your gathering")
	assert.Contains(t, home, `class="delivery-pill header__delivery"`)
	assert.Contains(t, home, "Delivery across Doha")
	assert.Contains(t, home, `type="search" name="q"`)
	assert.Contains(t, home, `class="menu__chips menu__chips--sticky"`)
	assert.Contains(t, home, `class="menu-row"`)
	assert.Contains(t, home, "Kunafa Tray")
	assert.Contains(t, home, `<card-add class="card-add" data-variant-id="`+variantID(kunafa, 0)+`"`)
	assert.Contains(t, home, `diet__item--vegetarian`, "tags match whatever their case")
	assert.Contains(t, home, `diet__item--contains-nuts`)
	assert.Contains(t, home, "How ordering works")
	assert.NotContains(t, home, `class="cart-bar"`, "no cart bar while the cart is empty")

	// Product pages: compact layout, labels block, special request.
	status, prod := s.page("/products/kunafa-tray")
	require.Equal(t, http.StatusOK, status)
	clean("product", prod)
	assert.Contains(t, prod, `class="product__diet"`)
	assert.Contains(t, prod, "Contains nuts")
	assert.Contains(t, prod, `name="properties[Special request]" form="product-form-template--main"`)
	status, prod = s.page("/products/saffron-cake")
	require.Equal(t, http.StatusOK, status)
	clean("product with options", prod)

	// Collection (cards; options mean "Choose"), menu page, list, search, 404.
	status, coll := s.page("/collections/kitchen")
	require.Equal(t, http.StatusOK, status)
	clean("collection", coll)
	assert.Contains(t, coll, "Saffron Cake")
	assert.Contains(t, coll, `class="card__choose"`)
	status, menu := s.page("/pages/menu")
	require.Equal(t, http.StatusOK, status)
	clean("menu page", menu)
	assert.Contains(t, menu, `data-menu-chip`)
	for _, path := range []string{"/collections", "/search?q=kunafa", "/no/such/page", "/blogs/news"} {
		_, body := s.page(path)
		clean(path, body)
	}

	// Quick add: after adding, cards show the stepper with the amount, the
	// cart bar and the drawer show the cart.
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variantID(kunafa, 0), "quantity": 2, "properties": map[string]any{"Special request": "Less syrup"}})
	_, home = s.page("/")
	assert.Contains(t, home, `<span class="card-add__qty" data-qty aria-live="polite">2</span>`)
	assert.Contains(t, home, `class="cart-bar"`)
	assert.Contains(t, home, "2 items")
	status, secs := s.page("/?sections=cart-drawer,cart-bar")
	require.Equal(t, http.StatusOK, status)
	var sections map[string]string
	require.NoError(t, json.Unmarshal([]byte(secs), &sections))
	assert.Contains(t, sections["cart-bar"], "QAR 170.00")
	assert.Contains(t, sections["cart-drawer"], "Special request: Less syrup", "the note goes with the item")
	_, cart := s.page("/cart")
	clean("cart", cart)
	assert.Contains(t, cart, "Special request: Less syrup")

	// The minimum order notice is the merchant's text.
	status, out = e.do(owner, http.MethodGet, e.store("/themes/"+th["id"].(string)+"/file?path=config/settings_data.json"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	data := strings.Replace(out["content"].(string), `"current": "Saffron"`, `"current": {"min_order_text": "Minimum order for delivery: QAR 50"}`, 1)
	status, out = e.do(owner, http.MethodPut, e.store("/themes/"+th["id"].(string)+"/file"), map[string]any{"path": "config/settings_data.json", "content": data})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, cart = s.page("/cart")
	assert.Contains(t, cart, "Minimum order for delivery: QAR 50")

	// Arabic: rtl, Arabic strings and labels.
	for _, path := range []string{"/ar", "/ar/products/kunafa-tray", "/ar/products/saffron-cake", "/ar/collections/kitchen", "/ar/pages/menu", "/ar/cart", "/ar/search?q=kunafa"} {
		status, body := s.page(path)
		require.Equal(t, http.StatusOK, status, path)
		clean(path, body)
		assert.Contains(t, body, `<html lang="ar" dir="rtl"`, path)
	}
	_, ar := s.page("/ar")
	assert.Contains(t, ar, "يحتوي على مكسرات")
	assert.Contains(t, ar, "منتجان", "Arabic plural for two items")
	assert.Contains(t, ar, "قائمتنا", "template text comes in Arabic")
}

func variantID(p map[string]any, i int) string {
	return p["variants"].([]any)[i].(map[string]any)["id"].(string)
}
