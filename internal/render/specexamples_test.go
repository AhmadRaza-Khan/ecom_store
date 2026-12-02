package render

import (
	"encoding/json"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/spec"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

var update = flag.Bool("update", false, "rewrite golden files")

var themeIDRe = regexp.MustCompile(`/t/[0-9a-f-]{36}/`)

const examplesGolden = "../theme/spec/testdata/examples.golden.json"

// The sample store every reference example renders against (the docs
// say so: "Examples use a sample store").
func sampleGlobals(st *state) map[string]any {
	published := time.Date(2026, 3, 14, 9, 30, 0, 0, time.UTC)
	img := func(name string, w, h int) *Obj {
		u := "https://cdn.sooquna.store/s/sample/" + name
		return newObj("image", u, map[string]any{"id": name, "src": u, "url": u, "width": w, "height": h, "alt": "Linen abaya", "aspect_ratio": float64(w) / float64(h),
			"media_type": "image", "position": 1})
	}
	featured := img("abaya.jpg", 1600, 2000)
	variants := []any{
		newObj("variant", "S / Sand", map[string]any{"id": "v1", "title": "S / Sand", "price": int64(45000), "available": true, "barcode": "6281000000011"}),
		newObj("variant", "M / Sand", map[string]any{"id": "v2", "title": "M / Sand", "price": int64(45000), "available": true}),
		newObj("variant", "L / Sand", map[string]any{"id": "v3", "title": "L / Sand", "price": int64(45000), "available": false}),
	}
	title := map[bool]string{true: "عباية كتان مطرزة", false: "Embroidered linen abaya"}[st.lang == "ar"]
	product := newObj("product", title, map[string]any{"id": "p1", "title": title, "handle": "embroidered-linen-abaya",
		"url": "/products/embroidered-linen-abaya", "description": html("<p>Soft <strong>linen</strong>, hand-embroidered in Doha.</p>"),
		"vendor": "Layla", "type": "Abayas", "tags": []any{"linen", "new", "summer"}, "price": int64(45000), "compare_at_price": int64(52000),
		"available": true, "featured_image": featured, "images": []any{featured}, "variants": variants, "metafields": map[string]any{}})
	product.Set("combined_listing", newObj("combined_listing", "Color", map[string]any{"role": "child", "option_name": "Color",
		"selected_value": "Sand", "available": true, "children": []any{
			map[string]any{"title": title, "url": "/products/embroidered-linen-abaya", "option_value": "Sand", "selected": true, "available": true},
			map[string]any{"title": "Embroidered linen abaya – Black", "url": "/products/embroidered-linen-abaya-black", "option_value": "Black",
				"selected": false, "available": true}}}))
	model := newObj("model", "https://assets.sooquna.store/s/sample/abaya.glb", map[string]any{"id": "m2", "media_type": "model",
		"alt": "Linen abaya in 3D", "position": 2, "preview_image": featured, "sources": []any{
			map[string]any{"url": "https://assets.sooquna.store/s/sample/abaya.glb", "mime_type": "model/gltf-binary", "format": "glb"},
			map[string]any{"url": "https://assets.sooquna.store/s/sample/abaya.usdz", "mime_type": "model/vnd.usdz+zip", "format": "usdz"}}})
	video := newObj("video", "https://assets.sooquna.store/s/sample/abaya.mp4", map[string]any{"id": "m3", "media_type": "video",
		"alt": "The abaya in motion", "position": 3, "duration": 12000, "aspect_ratio": 0.5625, "preview_image": featured, "sources": []any{
			map[string]any{"url": "https://assets.sooquna.store/s/sample/abaya.mp4", "mime_type": "video/mp4", "format": "mp4", "width": 1080, "height": 1920}}})
	external := newObj("external_video", "https://www.youtube.com/watch?v=dQw4w9WgXcQ", map[string]any{"id": "m4", "media_type": "external_video",
		"host": "youtube", "external_id": "dQw4w9WgXcQ", "alt": "Styling the abaya", "position": 4})
	product.Set("media", []any{featured, model, video, external})
	product.Set("featured_media", featured)
	second := newObj("product", "Royal oud gift set", map[string]any{"id": "p2", "title": "Royal oud gift set", "handle": "royal-oud-gift-set",
		"url": "/products/royal-oud-gift-set", "price": int64(32000), "available": true})
	collection := newObj("collection", "Abayas", map[string]any{"id": "c1", "title": "Abayas", "handle": "abayas", "url": "/collections/abayas",
		"products": []any{product, second}, "products_count": 2})
	article := newObj("article", "Dressing for Eid", map[string]any{"id": "a1", "title": "Dressing for Eid", "handle": "dressing-for-eid",
		"url": "/blogs/journal/dressing-for-eid", "author": "Mariam", "published_at": published})
	cart := map[string]any{"item_count": int64(3), "total_price": int64(122000), "currency": "QAR", "empty?": false, "items": []any{
		map[string]any{"title": "Embroidered linen abaya - M / Sand", "quantity": int64(2), "final_line_price": int64(90000)},
		map[string]any{"title": "Royal oud gift set", "quantity": int64(1), "final_line_price": int64(32000)},
	}}
	links := []any{
		newObj("link", "Abayas", map[string]any{"title": "Abayas", "url": "/collections/abayas"}),
		newObj("link", "Oud", map[string]any{"title": "Oud", "url": "/collections/oud"}),
	}
	menu := newObj("linklist", "Main menu", map[string]any{"handle": "main-menu", "title": "Main menu", "links": links})
	policies := []any{
		newObj("policy", "Refund policy", map[string]any{"title": "Refund policy", "url": "/policies/refund-policy", "kind": "refund"}),
		newObj("policy", "Privacy policy", map[string]any{"title": "Privacy policy", "url": "/policies/privacy-policy", "kind": "privacy"}),
	}
	shop := newObj("shop", "Layla Boutique", map[string]any{"name": "Layla Boutique", "currency": "QAR", "url": "https://layla.sooquna.store",
		"enabled_payment_types": []any{"cod", "visa", "skipcash"}, "policies": policies})
	locale := map[string]any{"iso_code": st.lang, "direction": map[bool]string{true: "rtl", false: "ltr"}[st.lang == "ar"],
		"endonym_name": map[bool]string{true: "العربية", false: "English"}[st.lang == "ar"]}
	return map[string]any{
		"page_title": title, "product": product, "collection": collection, "article": article, "cart": cart, "shop": shop,
		"collections": map[string]any{"all": newObj("collection", "All", map[string]any{"title": "All", "products_count": 24})},
		"linklists":   map[string]any{"main-menu": menu},
		"request":     map[string]any{"locale": locale, "page_type": "product"},
		"localization": map[string]any{"language": locale, "available_languages": []any{
			map[string]any{"iso_code": "en", "endonym_name": "English"}, map[string]any{"iso_code": "ar", "endonym_name": "العربية"}}},
		"routes":   map[string]any{"cart_url": "/cart", "account_login_url": "/account/login", "root_url": "/"},
		"template": newObj("template", "product", map[string]any{"name": "product"}),
		"features": map[string]any{"wishlist": true},
		"robots":   map[string]any{"sitemap": "https://layla.sooquna.store/sitemap.xml"},
		"loyalty": map[string]any{"enabled": true, "name": "Layla Rewards", "points_name": "points", "points_per_unit": 1, "unit": 100,
			"url": "/account/rewards"},
		"section": newObj("section", "", map[string]any{"id": "main", "settings": map[string]any{"heading": "New in"}, "blocks": []any{
			newObj("block", "", map[string]any{"id": "b1", "type": "text", "settings": map[string]any{"text": "Free delivery in Doha"},
				"sooquna_attributes": html(`data-block-id="b1"`)})}}),
		"customer_address": map[string]any{"name": "Mariam Al-Thani", "address1": "Building 12, Al Corniche St", "city": "Doha", "country": "Qatar",
			"zip": "", "province": ""},
	}
}

// Every example in the reference renders, and its output is the recorded
// one (go test ./internal/render -run TestSpecExamples -update rewrites it).
func TestSpecExamples(t *testing.T) {
	s, err := spec.Load()
	require.NoError(t, err)
	base := themepkg.Files{
		"config/settings_schema.json": []byte(`[{"name":"Brand","settings":[{"type":"color","id":"brand_color","default":"#8A1538"}]}]`),
		"assets/base.css":             []byte("body{}"),
		"assets/cart.js":              []byte(""),
		"layout/theme.liquid":         []byte("{{ content_for_layout }}"),
	}
	got := map[string]string{}
	for _, ex := range s.Examples() {
		files := themepkg.Files{}
		for k, v := range base {
			files[k] = v
		}
		for k, v := range ex.Files {
			files[k] = []byte(v)
		}
		files["templates/example.liquid"] = []byte(ex.Liquid)
		st := testState(t, files)
		if ex.Lang != "" {
			st.lang = ex.Lang
		}
		for k, v := range sampleGlobals(st) {
			st.globals[k] = v
		}
		out, err := st.renderFile("templates/example.liquid", nil)
		if !assert.NoError(t, err, ex.ID) {
			continue
		}
		assert.NotContains(t, out, "Liquid error", ex.ID)
		got[ex.ID] = themeIDRe.ReplaceAllString(strings.TrimSpace(out), "/t/1/") // theme IDs differ per run
	}
	if *update {
		b, err := json.MarshalIndent(got, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(examplesGolden, append(b, '\n'), 0o644))
		return
	}
	b, err := os.ReadFile(examplesGolden)
	require.NoError(t, err, "run with -update to record outputs")
	var want map[string]string
	require.NoError(t, json.Unmarshal(b, &want))
	assert.Equal(t, want, got)
}
