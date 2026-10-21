package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Languages and translations (specs 28): store languages, the Arabic
// storefront with translated content, outdated markers, handles, hreflang,
// the language form, formats, theme content and texts, CSV round trip.
func TestLocalization(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)
	s := e.storefront()
	s.page("/") // installs the theme

	// Languages: English primary, Arabic published.
	status, out := e.do(owner, http.MethodGet, e.store("/locales"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	locs := out["locales"].([]any)
	require.Len(t, locs, 2)
	assert.Equal(t, "en", locs[0].(map[string]any)["code"])
	assert.Equal(t, true, locs[0].(map[string]any)["primary"])
	assert.Equal(t, "rtl", locs[1].(map[string]any)["dir"])

	// An added language is unpublished: its prefix goes to the primary page.
	status, out = e.do(owner, http.MethodPost, e.store("/locales"), map[string]any{"locale": "fr"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	res, _ := s.get("/fr/collections/all")
	assert.Equal(t, http.StatusFound, res.StatusCode)
	assert.Equal(t, "/collections/all", res.Header.Get("Location"))
	status, _ = e.do(owner, http.MethodPatch, e.store("/locales/fr"), map[string]any{"published": true})
	require.Equal(t, http.StatusNoContent, status)
	status, fr := s.page("/fr/collections/all")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, fr, `lang="fr"`)
	status, _ = e.do(owner, http.MethodPatch, e.store("/locales/en"), map[string]any{"published": false})
	assert.Equal(t, http.StatusConflict, status, "the primary language stays published")
	status, _ = e.do(owner, http.MethodPost, e.store("/locales"), map[string]any{"locale": "xx"})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// Translate a product into Arabic.
	p := e.createProduct(tshirt("Linen Shirt"))
	pid := p["id"].(string)
	status, out = e.do(owner, http.MethodGet, e.store("/translations?resource_type=product&resource_id="+pid+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	keys := map[string]bool{}
	for _, f := range out["fields"].([]any) {
		keys[f.(map[string]any)["key"].(string)] = true
	}
	assert.True(t, keys["title"] && keys["option1.name"] && keys["option1.value:S"], "%v", keys)
	put := func(typ, id string, vals map[string]string) (int, map[string]any) {
		return e.do(owner, http.MethodPut, e.store("/translations"), map[string]any{"resource_type": typ, "resource_id": id, "locale": "ar", "values": vals})
	}
	status, out = put("product", pid, map[string]string{"title": "قميص كتان", "option1.name": "المقاس", "option1.value:S": "صغير",
		"body_html": "<p>قماش خفيف</p><script>x</script>"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	for _, f := range out["fields"].([]any) {
		m := f.(map[string]any)
		if m["key"] == "body_html" {
			assert.NotContains(t, m["value"], "<script")
		}
	}
	handle := p["handle"].(string)
	_, ar := s.page("/ar/products/" + handle)
	assert.Contains(t, ar, "قميص كتان")
	assert.Contains(t, ar, "صغير")
	assert.Contains(t, ar, `dir="rtl"`)
	_, en := s.page("/products/" + handle)
	assert.Contains(t, en, "Linen Shirt")
	assert.NotContains(t, en, "قميص كتان")
	status, _ = e.do(owner, http.MethodPut, e.store("/translations"), map[string]any{"resource_type": "product", "resource_id": pid, "locale": "en",
		"values": map[string]string{"title": "x"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "the primary language isn't translated here")

	// hreflang alternates for every published language.
	assert.Contains(t, en, `hreflang="ar" href="https://shop.sooquna.test/ar/products/`+handle+`"`)
	assert.Contains(t, en, `hreflang="x-default"`)

	// Changing the English title marks the Arabic one outdated.
	status, out = e.do(stepped(e.ownerID), http.MethodPut, e.store("/products/"+pid), productInputOf(p, "Linen Shirt (new)"))
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/translations?resource_type=product&resource_id="+pid+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	for _, f := range out["fields"].([]any) {
		m := f.(map[string]any)
		switch m["key"] {
		case "title":
			assert.Equal(t, true, m["outdated"])
		case "option1.name":
			assert.Equal(t, false, m["outdated"])
		}
	}
	status, out = e.do(owner, http.MethodGet, e.store("/translations/resources?type=product&locale=ar&status=outdated"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 1)

	// Translated handles (when the store turns them on).
	status, out = e.do(owner, http.MethodPut, e.store("/localization/settings"), map[string]any{"translate_handles": true, "arabic_digits": true,
		"money_formats": map[string]any{"fr": map[string]any{"money": "{{amount}} QAR (fr)"}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = put("product", pid, map[string]string{"handle": "قميص كتان"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	arHandle := "قميص-كتان"
	status, ar = s.page("/ar/products/" + url.PathEscape(arHandle))
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, ar, "قميص كتان")
	assert.Contains(t, ar, "ر.ق", "Arabic currency name")
	assert.Contains(t, ar, "١٢", "Arabic-Indic digits")
	status, _ = s.page("/products/" + handle)
	assert.Equal(t, http.StatusOK, status, "the Latin handle still works")
	_, frPage := s.page("/fr/products/" + handle)
	assert.Contains(t, frPage, "12.50 QAR (fr)", "the merchant's price format for French")
	status, _ = e.do(owner, http.MethodPut, e.store("/localization/settings"), map[string]any{"money_formats": map[string]any{"ar": map[string]any{"money": "<b>{{amount}}</b>"}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)

	// The language form: remembers the choice, same page in that language.
	res, _ = s.do(http.MethodPost, "/localization", "application/x-www-form-urlencoded",
		strings.NewReader("locale_code=ar&return_to=%2Fcollections%2Fall%3Fsort_by%3Dtitle-ascending"))
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "/ar/collections/all?sort_by=title-ascending", res.Header.Get("Location"))
	assert.Equal(t, "ar", s.cookies["localization"].Value)
	res, _ = s.do(http.MethodPost, "/localization", "application/x-www-form-urlencoded", strings.NewReader("locale_code=en&return_to=%2Far%2Fcart"))
	assert.Equal(t, "/cart", res.Header.Get("Location"))

	// Theme content and theme texts.
	status, list := e.do(owner, http.MethodGet, e.store("/themes"), nil)
	require.Equal(t, http.StatusOK, status)
	themeID := list["data"].([]any)[0].(map[string]any)["id"].(string)
	status, out = put("theme", themeID, map[string]string{"templates/index.json/sections/hero/blocks/heading/settings/heading": "قطع أنيقة للأيام الدافئة"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = put("theme_strings", themeID, map[string]string{"accessibility.skip_to_text": "انتقل إلى المحتوى الآن"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	_, home := s.page("/ar/")
	assert.Contains(t, home, "قطع أنيقة للأيام الدافئة")
	assert.Contains(t, home, "انتقل إلى المحتوى الآن")
	_, homeEn := s.page("/")
	assert.NotContains(t, homeEn, "قطع أنيقة")

	// A theme's rich text comes from JSON anyone with the code editor can
	// write: the Translate page gets it sanitized (the admin renders it).
	raw, _ := json.Marshal(`Hello <img src=x onerror="alert(1)"><script>alert(2)</script>`)
	status, out = e.do(owner, http.MethodPut, e.store("/themes/"+themeID+"/editor/draft"), map[string]any{"version": 0, "ops": []map[string]any{
		{"op": "set", "file": "templates/index.json", "path": "/sections/hero/blocks/heading/settings/heading", "value": json.RawMessage(raw)}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+themeID+"/editor/save"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/translations?resource_type=theme&resource_id="+themeID+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	var heading map[string]any
	for _, f := range out["fields"].([]any) {
		if m := f.(map[string]any); m["key"] == "templates/index.json/sections/hero/blocks/heading/settings/heading" {
			heading = m
		}
	}
	require.NotNil(t, heading)
	assert.Equal(t, "html", heading["kind"])
	assert.Contains(t, heading["source"], "Hello")
	assert.NotContains(t, heading["source"], "onerror")
	assert.NotContains(t, heading["source"], "<script")

	// CSV export and import.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, e.store("/translations/export?locale=ar&types=product"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	csvText := rec.Body.String()
	assert.Contains(t, csvText, "قميص كتان")
	assert.Contains(t, csvText, "outdated")
	edited := strings.Replace(csvText, "قميص كتان", "قميص من الكتان", 1)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, e.store("/translations/import"), bytes.NewReader([]byte(edited)))
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	req.Header.Set("Content-Type", "text/csv")
	rec = httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var imp map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &imp))
	assert.Positive(t, imp["updated"])
	status, out = e.do(owner, http.MethodGet, e.store("/translations?resource_type=product&resource_id="+pid+"&locale=ar"), nil)
	require.Equal(t, http.StatusOK, status)
	for _, f := range out["fields"].([]any) {
		if m := f.(map[string]any); m["key"] == "title" {
			assert.Equal(t, "قميص من الكتان", m["value"])
			assert.Equal(t, false, m["outdated"], "re-imported against the current source")
		}
	}

	// A shopper on /ar with an English browser checks out in Arabic.
	s2 := e.storefront()
	scarf := e.product("Wool Scarf", []string{"One"}, 5, nil)
	status, out = put("product", scarf["id"].(string), map[string]string{"title": "وشاح صوف"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	vid := scarf["variants"].([]any)[0].(map[string]any)["id"].(string)
	res, body := s2.do(http.MethodPost, "/ar/cart/add.js", "application/json", strings.NewReader(`{"id":"`+vid+`","quantity":1}`), "Accept-Language", "en-US")
	require.Equal(t, http.StatusOK, res.StatusCode, string(body))
	res, _ = s2.do(http.MethodGet, "/ar/checkout", "", nil, "Accept-Language", "en-US")
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	_, co := s2.page(res.Header.Get("Location"))
	assert.Contains(t, co, `lang="ar"`)
	assert.Contains(t, co, "وشاح صوف", "the line in Arabic")

	// No machine-translation provider configured.
	status, out = e.do(owner, http.MethodPost, e.store("/translations/auto"), map[string]any{"resource_type": "product", "resource_id": pid, "locale": "ar"})
	assert.Equal(t, http.StatusServiceUnavailable, status, "%v", out)

	// Removing a language removes its translations.
	status, _ = e.do(owner, http.MethodDelete, e.store("/locales/ar"), nil)
	require.Equal(t, http.StatusNoContent, status)
	var n int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM translations WHERE store_id = $1 AND locale = 'ar'`, e.storeID).Scan(&n))
	assert.Zero(t, n)
}
