package adminapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) feature(key string) map[string]any {
	e.t.Helper()
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/features/"+key), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return out
}

// setFeature switches a store feature (and/or its options).
func (e *env) setFeature(key string, enabled *bool, settings map[string]any) map[string]any {
	e.t.Helper()
	cur := e.feature(key)
	body := map[string]any{"version": cur["version"], "settings": settings}
	if enabled != nil {
		body["enabled"] = *enabled
	}
	status, out := e.do(plain(e.ownerID), http.MethodPut, e.store("/features/"+key), body)
	require.Equal(e.t, http.StatusOK, status, "%v", out)
	return out
}

func ptrBool(b bool) *bool { return &b }

func TestStoreFeatures(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	owner := plain(e.ownerID)

	// Defaults: COD confirmation on, wishlist off; options filled in.
	status, out := e.do(owner, http.MethodGet, e.store("/features"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	byKey := map[string]map[string]any{}
	for _, f := range out["data"].([]any) {
		m := f.(map[string]any)
		byKey[m["key"].(string)] = m
	}
	assert.Equal(t, true, byKey["cod_confirmation"]["enabled"])
	assert.Equal(t, false, byKey["wishlist"]["enabled"])
	assert.Equal(t, true, byKey["quick_view"]["enabled"])
	assert.Equal(t, []any{}, byKey["quick_view"]["fields"], "lists are never null (the admin reads .length)")
	assert.Equal(t, []any{}, byKey["quick_view"]["requires"])
	assert.Equal(t, float64(100), byKey["wishlist"]["settings"].(map[string]any)["max_items"])

	// Options are validated.
	status, out = e.do(owner, http.MethodPut, e.store("/features/wishlist"), map[string]any{"version": 0, "settings": map[string]any{"max_items": 5000}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodPut, e.store("/features/wishlist"), map[string]any{"version": 0, "settings": map[string]any{"nope": true}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	f := e.setFeature("wishlist", ptrBool(true), map[string]any{"max_items": 50})
	assert.Equal(t, true, f["enabled"])
	assert.Equal(t, float64(50), f["settings"].(map[string]any)["max_items"])
	assert.Equal(t, true, f["settings"].(map[string]any)["guest_wishlist"], "untouched options keep their default")
	assert.NotNil(t, f["enabled_at"])
	status, out = e.do(owner, http.MethodPut, e.store("/features/wishlist"), map[string]any{"version": 0, "enabled": false})
	assert.Equal(t, http.StatusConflict, status, "stale version: %v", out)
	assert.Equal(t, 1, e.auditCount("store_feature.enabled"))
	status, out = e.do(owner, http.MethodPut, e.store("/features/teleport"), map[string]any{"version": 0, "enabled": true})
	assert.Equal(t, http.StatusNotFound, status, "%v", out)

	// Staff without apps.manage can look but not switch.
	staff := e.addStaff("viewer@example.com", map[string]any{"permissions": []string{"orders.view"}})
	status, _ = e.do(plain(staff), http.MethodGet, e.store("/features"), nil)
	assert.Equal(t, http.StatusOK, status)
	status, _ = e.do(plain(staff), http.MethodPut, e.store("/features/quick_view"), map[string]any{"version": 0, "enabled": false})
	assert.Equal(t, http.StatusForbidden, status)

	// Plan-gated: gift cards need a plan with gift cards.
	var plan string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT p.key FROM subscriptions s JOIN plans p ON p.id = s.plan_id WHERE s.store_id = $1`, e.storeID).Scan(&plan))
	gc := e.feature("gift_cards")
	assert.Equal(t, plan != "starter", gc["available"])

	// Locked by the platform: off, and the merchant can't turn it back on.
	require.NoError(t, e.svc.Features.Lock(context.Background(), e.storeID, "reviews", true, "Spam reviews"))
	rv := e.feature("reviews")
	assert.Equal(t, true, rv["locked"])
	status, out = e.do(owner, http.MethodPut, e.store("/features/reviews"), map[string]any{"version": rv["version"], "enabled": true})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)

	// The storefront and the editor follow the switches.
	e.renderTheme()
	s := e.storefront()
	_, home := s.page("/")
	assert.Contains(t, home, `id="QuickView"`)
	e.setFeature("quick_view", ptrBool(false), nil)
	e.setFeature("announcement_bar", ptrBool(false), nil)
	_, home = s.page("/")
	assert.NotContains(t, home, `id="QuickView"`, "quick view off: no dialog")
	assert.NotContains(t, home, "data-quick-view")
	assert.NotContains(t, home, `class="announcement`, "announcement bar section renders nothing")
	assert.Contains(t, home, `id="sooquna-section-sections--header-group__header"`, "the rest of the page is unchanged")
	themeID := e.mainThemeID()
	status, st := e.do(owner, http.MethodGet, e.store("/themes/"+themeID+"/editor/state?template=templates/index.json"), nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, false, st["features"].(map[string]any)["announcement_bar"])
	assert.Equal(t, "announcement_bar", st["sections"].(map[string]any)["announcement-bar"].(map[string]any)["capability"])
}

// renderTheme makes sure the store has its theme installed (first visit).
func (e *env) renderTheme() {
	e.t.Helper()
	status, _ := e.storefront().page("/")
	require.Equal(e.t, http.StatusOK, status)
}

func (e *env) mainThemeID() string {
	e.t.Helper()
	var id string
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT id::text FROM themes WHERE store_id = $1 AND role = 'main'`, e.storeID).Scan(&id))
	return id
}
