package adminapi

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"

	"github.com/sooquna/sooquna/internal/cli"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// The sooquna CLI (specs-v2/47) against the real admin API: the bearer
// token is the test user's id.
func (e *env) cliServer() *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Test-User", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		r.Header.Set("X-Test-AMR", "pwd")
		e.router.ServeHTTP(w, r)
	}))
	e.t.Cleanup(srv.Close)
	return srv
}

var mockKeyring = sync.OnceFunc(keyring.MockInit)

func cliEnv(t *testing.T, srv *httptest.Server, user uuid.UUID) (*cli.Env, *bytes.Buffer) {
	t.Helper()
	mockKeyring()
	var out bytes.Buffer
	env := &cli.Env{Out: &out, Err: &out, HC: srv.Client(), EP: cli.Endpoints{API: srv.URL, Accounts: srv.URL},
		Vault: &cli.Vault{Dir: t.TempDir(), Service: "test:" + user.String()}}
	require.NoError(t, env.Vault.Save(cli.Credentials{AccessToken: user.String(), RefreshToken: "rt", ExpiresAt: time.Now().Add(time.Hour)}))
	return env, &out
}

func TestThemeCLI(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := plain(e.ownerID)
	status, lv := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
	require.Equal(t, http.StatusCreated, status, "%v", lv)
	live := lv["id"].(string)
	status, out := e.do(owner, http.MethodPost, e.store("/themes/"+live+"/publish"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)

	srv := e.cliServer()
	env, log := cliEnv(t, srv, e.ownerID)
	run := func(args ...string) error {
		t.Helper()
		log.Reset()
		return cli.Run(ctx, env, args)
	}

	// Pull the live theme into an empty folder: every file, fonts byte for byte.
	dir := t.TempDir()
	require.NoError(t, run("theme", "pull", dir, "--store", "shop"), log.String())
	local, err := cli.ReadLocal(dir, cli.Filter{})
	require.NoError(t, err)
	assert.Greater(t, len(local), 80)
	font, err := os.ReadFile(filepath.Join("..", "..", "themes", "sahil", "assets", "geist-latin-wght-normal.woff2"))
	require.NoError(t, err)
	assert.Equal(t, themepkg.Sha(font), local["assets/geist-latin-wght-normal.woff2"].Sha)
	require.NoError(t, run("theme", "pull", dir, "--store", "shop"))
	assert.Contains(t, log.String(), "0 files changed", "checksums match the platform's")

	// theme dev's development theme: made once, then reused.
	c := &cli.Client{HC: env.HC, EP: env.EP, Vault: env.Vault}
	_, err = c.UseStore(ctx, "shop")
	require.NoError(t, err)
	dev, created, err := c.Development(ctx, "Development (laptop)", cli.Files(local))
	require.NoError(t, err)
	require.True(t, created)
	assert.Equal(t, "development", dev.Role)
	_, created, err = c.Development(ctx, "Development (laptop)", nil)
	require.NoError(t, err)
	assert.False(t, created)
	link, err := c.Share(ctx, dev.ID)
	require.NoError(t, err)
	assert.Contains(t, link, "preview_theme=")
	err = c.Publish(ctx, dev.ID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Development themes can't be published")

	// Push: nothing changed, nothing sent.
	require.NoError(t, run("theme", "push", dir, "--store", "shop", "--theme", dev.ID), log.String())
	assert.Contains(t, log.String(), "0 saved, 0 deleted")

	// A change, a new font, a deletion and a broken section in one push: the
	// broken one is refused with its line, the rest saved.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "assets/base.css"), []byte("body{color:red}"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "assets/extra.woff2"), font, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sections/broken.liquid"), []byte("<div>\n{% if %}</div>"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(dir, "assets/wishlist.js")))
	err = run("theme", "push", dir, "--store", "shop", "--theme", "Development (laptop)")
	require.Error(t, err)
	assert.Contains(t, log.String(), "✗ sections/broken.liquid:2")
	assert.Contains(t, log.String(), "2 saved, 1 deleted")
	files := map[string]string{}
	status, out = e.do(owner, http.MethodGet, e.store("/themes/"+dev.ID+"/files"), nil)
	require.Equal(t, http.StatusOK, status)
	for _, f := range out["data"].([]any) {
		m := f.(map[string]any)
		files[m["path"].(string)] = m["sha"].(string)
	}
	assert.Equal(t, themepkg.Sha([]byte("body{color:red}")), files["assets/base.css"])
	assert.Equal(t, themepkg.Sha(font), files["assets/extra.woff2"])
	assert.NotContains(t, files, "sections/broken.liquid")
	assert.NotContains(t, files, "assets/wishlist.js")
	require.NoError(t, os.Remove(filepath.Join(dir, "sections/broken.liquid")))

	// The live theme needs --allow-live.
	err = run("theme", "push", dir, "--store", "shop", "--theme", "live")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--allow-live")

	// Batch limits and checks.
	many := make([]map[string]any, 51)
	for i := range many {
		many[i] = map[string]any{"path": "snippets/s" + strings.Repeat("x", i) + ".liquid", "content": "x"}
	}
	status, _ = e.do(owner, http.MethodPost, e.store("/themes/"+dev.ID+"/files/batch"), map[string]any{"files": many})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "at most 50 files")
	for _, bad := range []map[string]any{
		{"path": "../x.liquid", "content": "x"},
		{"path": "assets/a.woff2", "content": "text for a font"},
		{"path": "assets/a.woff2", "content_base64": "%%%"},
		{"path": "snippets/a.liquid"},
	} {
		status, out = e.do(owner, http.MethodPost, e.store("/themes/"+dev.ID+"/files/batch"), map[string]any{"files": []any{bad}})
		assert.Equal(t, http.StatusUnprocessableEntity, status, "%v %v", bad, out)
	}
	status, out = e.do(owner, http.MethodPost, e.store("/themes/"+dev.ID+"/files/batch"), map[string]any{"files": []any{
		map[string]any{"path": "snippets/gone.liquid", "delete": true}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, "unchanged", out["files"].([]any)[0].(map[string]any)["status"])

	// The raw file: any file, binary as is.
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, e.store("/themes/"+dev.ID+"/files/raw?path=assets/extra.woff2"), nil)
	req.Header.Set("X-Test-User", e.ownerID.String())
	req.Header.Set("X-Test-AMR", "pwd")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, font, rec.Body.Bytes())

	// Staff without code access can read, not write.
	viewer := e.addStaff("viewer@example.com", map[string]any{"permissions": []string{"online_store.themes.view"}})
	venv, vlog := cliEnv(t, srv, viewer)
	require.NoError(t, cli.Run(ctx, venv, []string{"theme", "list", "--store", "shop"}), vlog.String())
	assert.Contains(t, vlog.String(), "Development (laptop)")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "assets/base.css"), []byte("body{color:blue}"), 0o644))
	err = cli.Run(ctx, venv, []string{"theme", "push", dir, "--store", "shop", "--theme", dev.ID})
	require.Error(t, err)

	// Someone else's store.
	stranger := e.user("stranger@example.com", true)
	senv, _ := cliEnv(t, srv, stranger)
	err = cli.Run(ctx, senv, []string{"theme", "list", "--store", "shop"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "don't have access")

	// A new unpublished theme from the folder, then gone.
	require.NoError(t, run("theme", "push", dir, "--store", "shop", "--unpublished"), log.String())
	assert.Contains(t, log.String(), "unpublished")
	assert.Equal(t, 1, e.auditCount("theme.development_created"))
	require.NoError(t, run("theme", "delete", "--store", "shop", "--theme", dev.ID))
}
