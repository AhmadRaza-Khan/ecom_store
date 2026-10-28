package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Code editor (specs 19): saves with base_sha conflict detection, live vs
// draft error policy, history restore, restore points, references,
// rename/delete safety, assets and presence.
func TestThemeCodeEditor(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	status, lv := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", lv)
	live := lv["id"].(string)
	status, out := e.do(owner, http.MethodPost, e.store("/themes/"+live+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, dr := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", dr)
	draft := dr["id"].(string)
	base := func(id string) string { return e.store("/themes/" + id) }
	open := func(id, p string) map[string]any {
		t.Helper()
		status, f := e.do(owner, http.MethodGet, base(id)+"/code/file?path="+url.QueryEscape(p), nil)
		require.Equal(t, http.StatusOK, status, "%v", f)
		return f
	}
	save := func(id string, body map[string]any) (int, map[string]any) {
		return e.do(owner, http.MethodPut, base(id)+"/code/file", body)
	}

	// Create, then save with the sha the editor loaded.
	status, out = save(draft, map[string]any{"path": "snippets/note.liquid", "content": "<p>v1</p>", "create": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	sha1 := out["sha"].(string)
	status, _ = save(draft, map[string]any{"path": "snippets/note.liquid", "content": "<p>dup</p>", "create": true})
	assert.Equal(t, http.StatusConflict, status, "creating an existing file")
	status, out = save(draft, map[string]any{"path": "snippets/note.liquid", "content": "<p>v2</p>", "base_sha": sha1})
	require.Equal(t, http.StatusOK, status, "%v", out)

	// Two editors on the same file: the second save gets the saved content to merge.
	status, out = save(draft, map[string]any{"path": "snippets/note.liquid", "content": "<p>mine</p>", "base_sha": sha1})
	require.Equal(t, http.StatusConflict, status, "%v", out)
	assert.Equal(t, "theme_file_conflict", out["code"])
	assert.Equal(t, "<p>v2</p>", out["content"])
	assert.Equal(t, "<p>v2</p>", open(draft, "snippets/note.liquid")["content"], "no silent overwrite")

	// A Liquid syntax error: the live theme refuses it, a draft keeps it, flagged.
	broken := "<div>{% if %}</div>"
	status, out = save(live, map[string]any{"path": "snippets/broken.liquid", "content": broken, "create": true})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = save(draft, map[string]any{"path": "snippets/broken.liquid", "content": broken, "create": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["problems"])
	assert.NotEmpty(t, open(draft, "snippets/broken.liquid")["problems"], "the flag stays until fixed")

	// Live lint of unsaved content.
	status, out = e.do(owner, http.MethodPost, base(draft)+"/check/file", map[string]any{"path": "snippets/x.liquid", "content": broken})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["problems"])
	status, out = e.do(owner, http.MethodPost, base(draft)+"/check", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.NotEmpty(t, out["problems"])

	// History: restore the first version in two clicks (list, restore).
	status, out = e.do(owner, http.MethodGet, base(draft)+"/code/versions?path=snippets/note.liquid", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	vers := out["data"].([]any)
	require.Len(t, vers, 2)
	first := vers[1].(map[string]any)["id"].(string)
	status, out = e.do(owner, http.MethodGet, base(draft)+"/code/versions/"+first+"?path=snippets/note.liquid", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "<p>v1</p>", out["content"])
	status, out = e.do(owner, http.MethodPost, base(draft)+"/code/versions/"+first+"/restore", map[string]any{"path": "snippets/note.liquid"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "<p>v1</p>", open(draft, "snippets/note.liquid")["content"])

	// A file as installed is in its history from its first edit: the
	// original comes back in the same two clicks.
	installed := open(draft, "snippets/price.liquid")
	status, out = save(draft, map[string]any{"path": "snippets/price.liquid", "content": "<p>edited</p>", "base_sha": installed["sha"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, base(draft)+"/code/versions?path=snippets/price.liquid", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	vers = out["data"].([]any)
	require.Len(t, vers, 2, "the edit and the original")
	original := vers[1].(map[string]any)
	assert.Equal(t, installed["sha"], original["sha"])
	status, out = e.do(owner, http.MethodPost, base(draft)+"/code/versions/"+original["id"].(string)+"/restore", map[string]any{"path": "snippets/price.liquid"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, installed["content"], open(draft, "snippets/price.liquid")["content"])

	// References before a delete; required files are protected.
	status, out = save(draft, map[string]any{"path": "snippets/uses-note.liquid", "content": "{% render 'note' %}", "create": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, base(draft)+"/references?target=snippets/note.liquid", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	refs := out["data"].([]any)
	require.Len(t, refs, 1)
	assert.Equal(t, "snippets/uses-note.liquid", refs[0].(map[string]any)["path"])
	status, _ = e.do(owner, http.MethodDelete, base(draft)+"/code/file?path=layout/theme.liquid", nil)
	assert.Equal(t, http.StatusConflict, status)

	// Rename keeps content; delete records a history row.
	status, out = e.do(owner, http.MethodPost, base(draft)+"/code/rename", map[string]any{"path": "snippets/uses-note.liquid", "new_path": "snippets/note-user.liquid"})
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	assert.Equal(t, "{% render 'note' %}", open(draft, "snippets/note-user.liquid")["content"])
	status, _ = e.do(owner, http.MethodDelete, base(draft)+"/code/file?path=snippets/note-user.liquid", nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(owner, http.MethodGet, base(draft)+"/code/file?path=snippets/note-user.liquid", nil)
	assert.Equal(t, http.StatusNotFound, status)
	// Deleting a section the live theme's templates use is refused.
	status, out = e.do(owner, http.MethodGet, base(live)+"/references?target=sections/header.liquid", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	if len(out["data"].([]any)) > 0 {
		status, _ = e.do(owner, http.MethodDelete, base(live)+"/code/file?path=sections/header.liquid", nil)
		assert.Equal(t, http.StatusUnprocessableEntity, status, "the live theme must keep passing the theme check")
	}

	// Restore points: create, change, restore everything.
	status, snap := e.do(owner, http.MethodPost, base(draft)+"/snapshots", map[string]any{"name": "Before redesign"})
	require.Equal(t, http.StatusCreated, status, "%v", snap)
	status, out = save(draft, map[string]any{"path": "snippets/later.liquid", "content": "later", "create": true})
	require.Equal(t, http.StatusOK, status, "%v", out)
	cur := open(draft, "snippets/note.liquid")
	status, out = save(draft, map[string]any{"path": "snippets/note.liquid", "content": "changed", "base_sha": cur["sha"]})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, _ = e.do(owner, http.MethodPost, base(draft)+"/snapshots/"+snap["id"].(string)+"/restore", nil)
	require.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, "<p>v1</p>", open(draft, "snippets/note.liquid")["content"])
	status, _ = e.do(owner, http.MethodGet, base(draft)+"/code/file?path=snippets/later.liquid", nil)
	assert.Equal(t, http.StatusNotFound, status, "files added after the restore point are gone")
	status, out = e.do(owner, http.MethodGet, base(draft)+"/snapshots", nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Len(t, out["data"], 2, "the restore itself left a restore point")

	// A new custom page on the live theme is offered to pages immediately.
	status, out = save(live, map[string]any{"path": "custom_pages/foo.liquid", "create": true,
		"content": "<h1>{{ page.title }}</h1>{% schema %}{\"name\":\"Foo\",\"settings\":[]}{% endschema %}"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/theme-templates?type=page"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Contains(t, out["custom_pages"], "foo")

	// Assets: SVGs are sanitized; unknown types refused.
	up := func(name string, body []byte) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, base(draft)+"/assets?name="+name, bytes.NewReader(body))
		req.Header.Set("X-Test-User", e.ownerID.String())
		req.Header.Set("X-Test-AMR", "pwd")
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	status, out = up("logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><circle r="4"/></svg>`))
	require.Equal(t, http.StatusCreated, status, "%v", out)
	svg := open(draft, "assets/logo.svg")["content"].(string)
	assert.NotContains(t, svg, "<script")
	assert.Contains(t, svg, "circle")
	status, _ = up("tool.exe", []byte("MZ"))
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	status, out = up("brochure.pdf", []byte("%PDF-1.4"))
	assert.Equal(t, http.StatusCreated, status, "%v", out)

	// Presence: the others who have the theme open.
	staff := e.user("dev@example.com", true)
	_, err := e.owner.Exec(context.Background(), `INSERT INTO store_members (store_id, user_id, kind, role_key, status, accepted_at)
		VALUES ($1, $2, 'staff', 'admin', 'active', now())`, e.storeID, staff)
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPost, base(draft)+"/presence", map[string]any{"file": "snippets/note.liquid"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Empty(t, out["data"])
	status, out = e.do(plain(staff), http.MethodPost, base(draft)+"/presence", map[string]any{"file": "layout/theme.liquid"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	others := out["data"].([]any)
	require.Len(t, others, 1)
	assert.Equal(t, "snippets/note.liquid", others[0].(map[string]any)["file"])

	// The Liquid reference for autocomplete.
	status, spec := e.do(owner, http.MethodGet, e.store("/liquid/spec.json"), nil)
	require.Equal(t, http.StatusOK, status, "%v", spec)
	assert.NotEmpty(t, spec["filters"])
	assert.NotEmpty(t, spec["objects"])
}
