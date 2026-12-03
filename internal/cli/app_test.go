package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePartner is the partner API the app commands use, in memory.
type fakePartner struct {
	mu       sync.Mutex
	orgs     []map[string]string
	versions []appVersion
	uploads  []map[string][]byte // files of each uploaded zip
	queries  []string
	released []string
}

func newPartner(t *testing.T, orgs ...map[string]string) (*fakePartner, *httptest.Server) {
	t.Helper()
	f := &fakePartner{orgs: orgs}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePartner) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer at" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/admin/v1")
	switch {
	case p == "/me/organizations":
		writeJSON(w, map[string]any{"organizations": f.orgs})
	case p == "/partners/org1/apps":
		writeJSON(w, map[string]any{"data": []partnerApp{{ID: "app1", Name: "Reviews", Handle: "reviews"}, {ID: "app2", Name: "Other", Handle: "other"}}})
	case p == "/partners/org1/apps/app1/versions" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"data": f.versions})
	case p == "/partners/org1/apps/app1/versions" && r.Method == http.MethodPost:
		b, _ := io.ReadAll(r.Body)
		files := unzipFiles(b)
		f.uploads = append(f.uploads, files)
		f.queries = append(f.queries, r.URL.RawQuery)
		v := appVersion{ID: "v" + string(rune('0'+len(f.uploads))), Version: "1.0.0", Status: "draft"}
		if r.URL.Query().Get("release") == "true" {
			v.Status = "released"
		}
		v.Checks = append(v.Checks, struct {
			Key    string `json:"key"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		}{Key: "arabic", Status: "warn", Detail: "no Arabic locale"}, struct {
			Key    string `json:"key"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		}{Key: "manifest", Status: "pass"})
		writeJSON(w, v)
	case strings.HasPrefix(p, "/partners/org1/apps/app1/versions/") && strings.HasSuffix(p, "/release"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/partners/org1/apps/app1/versions/"), "/release")
		for _, v := range f.versions {
			if v.ID == id {
				f.released = append(f.released, id)
				v.Status = "released"
				writeJSON(w, v)
				return
			}
		}
		http.NotFound(w, r)
	case strings.HasPrefix(p, "/partners/"):
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "not_found", "message": "Organization not found."}})
	default:
		http.NotFound(w, r)
	}
}

var partnerOrg = map[string]string{"id": "org1", "type": "partner", "name": "Agency"}

func TestAppInitDeployVersionsRelease(t *testing.T) {
	f, srv := newPartner(t, partnerOrg, map[string]string{"id": "m1", "type": "merchant", "name": "My shop"})
	env, out := testEnv(t, srv, true)
	dir := t.TempDir()

	// init scaffolds the manifest and a theme extension; twice is refused.
	require.NoError(t, run(t, env, "app", "init", dir, "--name", "Star Reviews", "--handle", "reviews"))
	assert.Contains(t, out.String(), "Created an app")
	toml, err := os.ReadFile(filepath.Join(dir, appManifest))
	require.NoError(t, err)
	assert.Contains(t, string(toml), `name = "Star Reviews"`)
	assert.Contains(t, string(toml), `handle = "reviews"`)
	for _, p := range []string{"extensions/theme/blocks/rating.liquid", "extensions/theme/embeds/widget.liquid", "extensions/theme/assets/app.js"} {
		assert.FileExists(t, filepath.Join(dir, p))
	}
	assert.ErrorContains(t, run(t, env, "app", "init", dir), "already has")

	// Dotfiles stay out of the bundle.
	writeFile(t, dir, "extensions/.secret", "x")
	writeFile(t, dir, "extensions/theme/.cache/a", "x")

	// deploy uploads the manifest and extensions, and shows warnings.
	out.Reset()
	require.NoError(t, run(t, env, "app", "deploy", dir, "--message", "First"))
	require.Len(t, f.uploads, 1)
	files := f.uploads[0]
	assert.Contains(t, files, appManifest)
	assert.Contains(t, files, "extensions/theme/blocks/rating.liquid")
	assert.NotContains(t, files, "extensions/.secret")
	assert.NotContains(t, files, "extensions/theme/.cache/a")
	assert.Contains(t, f.queries[0], "message=First")
	assert.Contains(t, f.queries[0], "release=false")
	assert.Contains(t, out.String(), "warning  arabic: no Arabic locale")
	assert.NotContains(t, out.String(), "manifest")
	assert.Contains(t, out.String(), "Uploaded Reviews 1.0.0. Release it with: sooquna app release 1.0.0")

	out.Reset()
	require.NoError(t, run(t, env, "app", "deploy", "--path", dir, "--release"))
	assert.Contains(t, f.queries[1], "release=true")
	assert.Contains(t, out.String(), "Released Reviews 1.0.0: stores that installed it move to it now.")

	// versions: none yet, then a list.
	out.Reset()
	require.NoError(t, run(t, env, "app", "versions", dir))
	assert.Contains(t, out.String(), "Reviews has no versions yet")
	f.versions = []appVersion{
		{ID: "va", Version: "1.1.0", Status: "draft", Message: "Faster\nand more", Pending: 2},
		{ID: "vb", Version: "1.0.0", Status: "released", Current: true, Stores: 12},
	}
	out.Reset()
	require.NoError(t, run(t, env, "app", "versions", dir))
	assert.Contains(t, out.String(), "1.1.0")
	assert.Contains(t, out.String(), "Faster")
	assert.NotContains(t, out.String(), "and more")
	assert.Regexp(t, `1\.0\.0\s+current\s+12 stores`, out.String())

	// release finds the version (a leading v is fine).
	out.Reset()
	require.NoError(t, run(t, env, "app", "release", "v1.1.0", dir))
	assert.Equal(t, []string{"va"}, f.released)
	assert.Contains(t, out.String(), "Released Reviews 1.1.0.")
	assert.ErrorContains(t, run(t, env, "app", "release", "9.9.9", dir), "has no version 9.9.9")
	assert.ErrorContains(t, run(t, env, "app", "release"), "give the version")
}

func TestAppOrgAndManifestErrors(t *testing.T) {
	dir := t.TempDir()

	// No manifest.
	_, srv := newPartner(t, partnerOrg)
	env, _ := testEnv(t, srv, true)
	assert.ErrorContains(t, run(t, env, "app", "deploy", dir), "no sooquna.app.toml")
	assert.ErrorContains(t, run(t, env, "app", "versions", dir), "no sooquna.app.toml")

	// A manifest that doesn't parse, or has no handle.
	writeFile(t, dir, appManifest, "name = ")
	assert.ErrorContains(t, run(t, env, "app", "deploy", dir), appManifest)
	writeFile(t, dir, appManifest, `name = "x"`)
	assert.ErrorContains(t, run(t, env, "app", "deploy", dir), "set handle")

	// No extensions folder is fine; an unknown handle isn't.
	writeFile(t, dir, appManifest, "name = \"x\"\nhandle = \"missing\"\n")
	assert.ErrorContains(t, run(t, env, "app", "deploy", dir), `no app with handle "missing"`)

	// Not in a partner organization.
	_, none := newPartner(t, map[string]string{"id": "m1", "type": "merchant", "name": "Shop"})
	env, _ = testEnv(t, none, true)
	writeFile(t, dir, appManifest, "handle = \"reviews\"\n")
	assert.ErrorContains(t, run(t, env, "app", "deploy", dir), "not in a partner organization")

	// In several: --org picks one, an unknown one is the API's error.
	_, many := newPartner(t, partnerOrg, map[string]string{"id": "org2", "type": "partner", "name": "Studio"})
	env, out := testEnv(t, many, true)
	err := run(t, env, "app", "deploy", dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "several partner organizations")
	assert.Contains(t, err.Error(), "Studio (org2)")
	require.NoError(t, run(t, env, "app", "deploy", dir, "--org", "org1"))
	assert.Contains(t, out.String(), "Uploaded Reviews")
	assert.Error(t, run(t, env, "app", "deploy", dir, "--org", "nope"))

	// Unknown command, bad flag, and bare `app` prints usage.
	assert.ErrorContains(t, run(t, env, "app", "frobnicate"), `unknown command "app frobnicate"`)
	assert.Error(t, run(t, env, "app", "deploy", "--bogus"))
	out.Reset()
	require.NoError(t, run(t, env, "app"))
	assert.Contains(t, out.String(), "sooquna app deploy")
}

func TestAppInitDefaults(t *testing.T) {
	_, srv := newPartner(t)
	env, _ := testEnv(t, srv, false)
	dir := t.TempDir()
	require.NoError(t, run(t, env, "app", "init", "--path", dir))
	b, err := os.ReadFile(filepath.Join(dir, appManifest))
	require.NoError(t, err)
	assert.Contains(t, string(b), `name = "My app"`)
	assert.Contains(t, string(b), `handle = "my-app"`)
}
