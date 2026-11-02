package adminapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Anbar (themes/anbar): every template renders in English and Arabic with
// no Liquid errors or missing strings, and its own parts work on real data:
// scent notes from metafields (cards, product page, the home spotlight),
// the gift badge from a tag, occasions and gift sets from collections, story
// bands that take a product metafield, and the cart's gift message hint.
func TestStorefrontRendersAnbar(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)
	t.Cleanup(func() { assert.Empty(t, e.renderLog.String(), "no render errors") })
	stock := []map[string]any{{"location_id": e.location("Boutique"), "available": 20}}

	oud := e.createProduct(map[string]any{
		"title": "Cambodi Oud Oil", "status": "active", "vendor": "Bait Al Oud", "product_type": "Fragrance",
		"tags": []string{"gift", "bestseller"}, "body_html": "<p>Aged Cambodian oud oil: deep, sweet and long-lasting.</p>",
		"options": []map[string]any{{"name": "Size", "values": []map[string]any{{"value": "3 ml"}, {"value": "12 ml"}}}},
		"variants": []map[string]any{
			{"options": []string{"3 ml"}, "price": "250.00", "inventory_quantities": stock},
			{"options": []string{"12 ml"}, "price": "850.00", "inventory_quantities": stock},
		},
	})
	set := e.createProduct(map[string]any{
		"title": "Oud Discovery Set", "status": "active", "vendor": "Bait Al Oud", "product_type": "Gift sets",
		"body_html": "<p>Oud oil, bakhoor and a mini perfume in a box.</p>",
		"variants":  []map[string]any{{"price": "399.00", "inventory_quantities": stock}},
	})
	mabkhara := e.createProduct(map[string]any{
		"title": "Electric Mabkhara", "status": "active", "vendor": "Mabkhara", "product_type": "Incense",
		"variants": []map[string]any{{"price": "149.00", "inventory_quantities": stock}},
	})
	status, out := e.do(owner, http.MethodPut, e.store("/metafields"), map[string]any{"owner_type": "product", "owner_id": oud["id"], "metafields": []map[string]any{
		{"namespace": "fragrance", "key": "top", "type": "single_line_text", "value": "Saffron, pink pepper"},
		{"namespace": "fragrance", "key": "heart", "type": "single_line_text", "value": "Cambodian oud, rose"},
		{"namespace": "fragrance", "key": "base", "type": "single_line_text", "value": "Amber, sandalwood"},
		{"namespace": "fragrance", "key": "how_to_use", "type": "multi_line_text", "value": "Warm a drop between the wrists.\nLayer over bakhoor."},
	}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	collection := func(title string, ids ...any) {
		t.Helper()
		status, col := e.do(owner, http.MethodPost, e.store("/collections"), map[string]any{"kind": "manual", "title": title, "published": true})
		require.Equal(t, http.StatusCreated, status, "%v", col)
		status, out := e.do(owner, http.MethodPost, e.store("/products/bulk"), map[string]any{
			"action": "add_to_collections", "ids": ids, "collection_ids": []string{col["id"].(string)}})
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	collection("Fragrance", oud["id"], mabkhara["id"])
	collection("Gift sets", set["id"])
	collection("Skincare", mabkhara["id"])
	e.setFeature("gift_message", ptrBool(true), nil)

	// Install Anbar from the library and publish it, then add Arabic.
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "anbar"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	assert.Equal(t, "Anbar", th["name"])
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
		assert.NotContains(t, body, "anbar.", path, "every Anbar string is translated")
	}

	// Home: the header over the hero, signature scents with notes and the
	// gift badge, occasions, the notes spotlight, gift sets.
	status, home := s.page("/")
	require.Equal(t, http.StatusOK, status, home)
	clean("/", home)
	assert.Contains(t, home, "header--center header--sticky header--overlay")
	assert.Contains(t, home, "Scents that stay with you")
	assert.Contains(t, home, `<p class="card__notes">Cambodian oud, rose</p>`, "the card's notes line is the heart notes")
	assert.Contains(t, home, `class="card__gift"`, "tagged gift")
	assert.Contains(t, home, `class="occasions occasions--3"`)
	assert.Contains(t, home, `href="/collections/gift-sets"`, "an occasion tile links its collection")
	assert.Contains(t, home, `<p class="notes__text">Saffron, pink pepper</p>`, "the spotlight shows the oud's notes")
	assert.Contains(t, home, `class="gift-set"`)
	assert.Contains(t, home, "Oud Discovery Set")
	assert.Contains(t, home, "Oud oil, bakhoor and a mini perfume in a box.", "what's inside comes from the description")

	// Product page: centred gallery, the notes, and story bands: the first
	// takes the product's fragrance.how_to_use metafield, the second its text.
	status, prod := s.page("/products/cambodi-oud-oil")
	require.Equal(t, http.StatusOK, status)
	clean("product", prod)
	assert.Contains(t, prod, "product product--centered")
	assert.Contains(t, prod, "Heart notes")
	assert.Contains(t, prod, "Amber, sandalwood")
	assert.Contains(t, prod, "Warm a drop between the wrists.<br")
	assert.NotContains(t, prod, "Apply to the pulse points", "the metafield replaces the default text")
	assert.Contains(t, prod, "Keeping it well")
	// No notes on the mabkhara: no notes section, no notes line.
	status, plainProd := s.page("/products/electric-mabkhara")
	require.Equal(t, http.StatusOK, status)
	clean("product without notes", plainProd)
	assert.NotContains(t, plainProd, `class="notes__list"`)
	assert.Contains(t, plainProd, "Apply to the pulse points", "without the metafield the band keeps its text")

	// Collection, list, search, blog, 404, cart with the gift message hint.
	status, coll := s.page("/collections/fragrance")
	require.Equal(t, http.StatusOK, status)
	clean("collection", coll)
	assert.Contains(t, coll, "grid--3")
	assert.NotContains(t, coll, "header--overlay", "the header is only transparent on the home page")
	for _, path := range []string{"/collections", "/search?q=oud", "/no/such/page", "/blogs/news", "/pages/contact"} {
		_, body := s.page(path)
		clean(path, body)
	}
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variantID(set, 0), "quantity": 1})
	_, cart := s.page("/cart")
	clean("cart", cart)
	assert.Contains(t, cart, "Add a gift message at checkout.")

	// Arabic: rtl, Arabic strings and template text.
	for _, path := range []string{"/ar", "/ar/products/cambodi-oud-oil", "/ar/products/electric-mabkhara", "/ar/collections/fragrance", "/ar/cart", "/ar/search?q=oud"} {
		status, body := s.page(path)
		require.Equal(t, http.StatusOK, status, path)
		clean(path, body)
		assert.Contains(t, body, `<html lang="ar" dir="rtl"`, path)
	}
	_, ar := s.page("/ar")
	assert.Contains(t, ar, "عطور تبقى معك", "template text comes in Arabic")
	assert.Contains(t, ar, "تسوّق حسب المناسبة")
	_, arProd := s.page("/ar/products/cambodi-oud-oil")
	assert.Contains(t, arProd, "القلب", "notes labels in Arabic")
	_, arCart := s.page("/ar/cart")
	assert.Contains(t, arCart, "يمكنك إضافة رسالة إهداء عند الدفع.")
}
