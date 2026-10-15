package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/render"
)

// Visual editor (specs 20): state, draft ops with server-side value checks,
// design-mode preview with the draft, save, discard, templates, preview
// links and the link picker.
func TestThemeVisualEditor(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	render.Subscribe(e.bus, e.rc)
	owner := plain(e.ownerID)
	status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", th)
	id := th["id"].(string)
	status, out := e.do(owner, http.MethodPost, e.store("/themes/"+id+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	base := e.store("/themes/" + id)
	ops := func(version float64, list ...map[string]any) (int, map[string]any) {
		return e.do(owner, http.MethodPut, base+"/editor/draft", map[string]any{"version": version, "ops": list})
	}
	const tpl = "templates/index.json"
	set := func(path string, v any) map[string]any {
		raw, _ := json.Marshal(v)
		return map[string]any{"op": "set", "file": tpl, "path": path, "value": json.RawMessage(raw)}
	}

	// State: the template, its section groups, schemas and a design token.
	status, st := e.do(owner, http.MethodGet, base+"/editor/state?template="+tpl, nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, []any{"header-group", "footer-group"}, st["groups"])
	files := st["files"].(map[string]any)
	assert.Contains(t, files, tpl)
	assert.Contains(t, files, "sections/header-group.json")
	assert.Contains(t, st["sections"], "image-banner")
	assert.Contains(t, st["blocks"], "button")
	token := st["design_token"].(string)
	assert.Len(t, token, 48)

	// Change a heading and move a section: stored in the draft only.
	status, out = ops(0,
		set("/sections/hero/blocks/heading/settings/heading", "Ramadan collection"),
		map[string]any{"op": "move", "file": tpl, "from": "/order/1", "path": "/order/0"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.EqualValues(t, 1, out["version"])
	var doc struct {
		Order []string `json:"order"`
	}
	raw, _ := json.Marshal(out["files"].(map[string]any)[tpl])
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.Equal(t, "features", doc.Order[0])

	// Add a button block linking to a custom page (typed link from the picker).
	status, out = ops(1,
		set("/sections/hero/blocks/cta", map[string]any{"type": "button", "settings": map[string]any{"label": "Size guide",
			"link": map[string]any{"type": "custom_page", "name": "size-guide"}}}),
		map[string]any{"op": "add", "file": tpl, "path": "/sections/hero/block_order/-", "value": json.RawMessage(`"cta"`)})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Invalid values from a crafted request are refused, and change nothing.
	for name, op := range map[string]map[string]any{
		"script link":     set("/sections/hero/blocks/button/settings/link", "javascript:alert(1)"),
		"out of range":    set("/sections/hero/settings/overlay", 900),
		"unknown setting": set("/sections/hero/settings/nope", "x"),
		"unknown section": set("/sections/zz", map[string]any{"type": "no-such-section"}),
		"not editor file": {"op": "set", "file": "layout/theme.liquid", "path": "", "value": json.RawMessage(`"x"`)},
	} {
		status, out = ops(2, op)
		assert.Contains(t, []int{http.StatusUnprocessableEntity}, status, "%s: %v", name, out)
	}

	// HTML settings need code permission.
	mgr := e.user("manager@example.com", true)
	_, err := e.owner.Exec(context.Background(), `INSERT INTO store_members (store_id, user_id, kind, role_key, status, accepted_at)
		VALUES ($1, $2, 'staff', 'store_manager', 'active', now())`, e.storeID, mgr)
	require.NoError(t, err)
	status, out = e.do(plain(mgr), http.MethodPut, base+"/editor/draft", map[string]any{"version": 2, "ops": []any{
		set("/sections/hero/blocks/raw", map[string]any{"type": "custom-html", "settings": map[string]any{"html": "<b>hi</b>"}})}})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)
	status, out = e.do(plain(mgr), http.MethodPut, base+"/editor/draft", map[string]any{"version": 1, "ops": []any{
		set("/sections/hero/blocks/heading/settings/heading", "Headline zq7")}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Contains(t, out["notice"], "also changed", "someone else's draft: a notice, not a rejection")

	// The draft survives a reload (closing the browser mid-edit).
	status, st = e.do(owner, http.MethodGet, base+"/editor/state?template="+tpl, nil)
	require.Equal(t, http.StatusOK, status, "%v", st)
	assert.Equal(t, []any{tpl}, st["draft"].(map[string]any)["files"])
	assert.Contains(t, string(must(json.Marshal(st["files"].(map[string]any)[tpl]))), "Headline zq7")

	// Design-mode preview renders the draft; the live store doesn't.
	s := e.storefront()
	_, live := s.page("/")
	assert.Contains(t, live, "Effortless pieces for warm days")
	assert.NotContains(t, live, "data-section-id")
	_, design := s.page("/?design_token=" + token)
	assert.Contains(t, design, "Headline zq7")
	assert.Contains(t, design, `data-section-id="template--hero"`)
	assert.Contains(t, design, `data-block-id="heading"`)
	assert.Contains(t, design, `href="/custom/size-guide"`)
	assert.Less(t, strings.Index(design, `data-section-id="template--features"`), strings.Index(design, `data-section-id="template--hero"`), "moved first")
	_, sec := s.page("/?section_id=template--hero&design_token=" + token)
	assert.True(t, strings.HasPrefix(strings.TrimSpace(sec), `<section id="shopify-section-template--hero"`) ||
		strings.HasPrefix(strings.TrimSpace(sec), `<div id="shopify-section-template--hero"`), sec[:min(len(sec), 120)])
	assert.Contains(t, sec, "Headline zq7")
	_, bad := s.page("/?design_token=" + strings.Repeat("0", 48))
	assert.NotContains(t, bad, "Headline zq7", "an unknown token shows the live store")

	// Save: files written, draft cleared, the live store updated.
	status, out = e.do(owner, http.MethodPost, base+"/editor/save", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, []any{tpl}, out["files"])
	e.drainEvents() // the store's cached pages are purged
	status, _ = e.do(owner, http.MethodPost, base+"/editor/save", nil)
	assert.Equal(t, http.StatusConflict, status, "nothing left to save")
	_, live = s.page("/")
	assert.Contains(t, live, "Headline zq7")
	assert.Contains(t, live, `href="/custom/size-guide"`)
	assert.Equal(t, 1, e.auditCount("theme.customized"))

	// Discard drops unsaved changes.
	status, out = ops(0, set("/sections/hero/blocks/heading/settings/heading", "Throwaway"))
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(owner, http.MethodDelete, base+"/editor/draft", nil)
	require.Equal(t, http.StatusNoContent, status)
	_, design = s.page("/?design_token=" + token)
	assert.NotContains(t, design, "Throwaway")

	// Theme settings go through settings_data.json.
	status, out = e.do(owner, http.MethodPut, base+"/editor/draft", map[string]any{"version": 0, "ops": []any{
		map[string]any{"op": "set", "file": "config/settings_data.json", "path": "/current", "value": json.RawMessage(`{"scheme_1_background":"#123456"}`)}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(owner, http.MethodPut, base+"/editor/draft", map[string]any{"version": 0, "ops": []any{
		map[string]any{"op": "set", "file": "config/settings_data.json", "path": "/current/scheme_1_background", "value": json.RawMessage(`"red;}"`)}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	_, design = s.page("/?design_token=" + token)
	assert.Contains(t, strings.ToLower(design), "#123456")
	status, _ = e.do(owner, http.MethodDelete, base+"/editor/draft", nil)
	require.Equal(t, http.StatusNoContent, status)

	// Alternate templates.
	status, out = e.do(owner, http.MethodPost, base+"/templates", map[string]any{"type": "product", "suffix": "preorder"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Equal(t, "templates/product.preorder.json", out["path"])
	status, _ = e.do(owner, http.MethodPost, base+"/templates", map[string]any{"type": "product", "suffix": "preorder"})
	assert.Equal(t, http.StatusConflict, status)

	// A 7-day preview link, and the link picker.
	status, out = e.do(owner, http.MethodPost, base+"/preview-links", nil)
	require.Equal(t, http.StatusCreated, status, "%v", out)
	assert.Contains(t, out["url"], "preview_theme=")
	status, out = e.do(owner, http.MethodGet, e.store("/link-picker/search?type=fixed"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["data"])
	status, out = e.do(plain(mgr), http.MethodGet, e.store("/link-picker/search?type=custom_page"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["data"])
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
