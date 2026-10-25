package adminapi

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Migration 202610240059 gives stores still on Sahil 1.0.0 the hero fix:
// unedited stylesheets take it (and the theme reloads); edited ones stay
// the merchant's.
func TestSahilHeroFixReachesVersion100(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	owner := plain(e.ownerID)

	fixed, err := os.ReadFile("../../themes/sahil/assets/base.css")
	require.NoError(t, err)
	require.Contains(t, string(fixed), ".banner__media { position: absolute; inset: 0; overflow: hidden; }")
	// Sahil 1.0.0's stylesheet: the rules as they were.
	old := regexp.MustCompile(`/\* The picture fills the banner;[^*]*\*/\n\.banner__media \{ position: absolute; inset: 0; overflow: hidden; \}`).
		ReplaceAllString(string(fixed), ".banner__media { position: relative; }")
	old = strings.Replace(old, "padding-block: 2.5rem; min-height: inherit; }", "padding-block: 2.5rem; }", 1)
	require.NotEqual(t, string(fixed), old)
	oldSha := themepkg.Sha([]byte(old))

	install := func() string {
		status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
		require.Equal(t, http.StatusCreated, status, "%v", th)
		return th["id"].(string)
	}
	clean, edited := install(), install()

	// Put the library and both copies back on 1.0.0; the second copy's
	// stylesheet is the merchant's own.
	_, err = e.owner.Exec(ctx, `INSERT INTO library_blobs (sha, size, data) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, oldSha, len(old), []byte(old))
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO library_themes (key, version, name, manifest, is_default, latest) VALUES ('sahil', '1.0.0', 'Sahil', '{}', false, false)`)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO library_theme_files (key, version, path, sha, size) VALUES ('sahil', '1.0.0', 'assets/base.css', $1, $2)`, oldSha, len(old))
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE themes SET library_version = '1.0.0' WHERE store_id = $1 AND id = ANY($2::uuid[])`, e.storeID, []string{clean, edited})
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE theme_files SET sha = $1, size = $2 WHERE store_id = $3 AND theme_id = $4 AND path = 'assets/base.css'`, oldSha, len(old), e.storeID, clean)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE theme_files SET sha = $1, size = $2, library = false WHERE store_id = $3 AND theme_id = $4 AND path = 'assets/base.css'`, oldSha, len(old), e.storeID, edited)
	require.NoError(t, err)
	version := func(id string) (v int) {
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT version FROM themes WHERE store_id = $1 AND id = $2`, e.storeID, id).Scan(&v))
		return v
	}
	before := version(clean)

	// The migration's Up, as goose runs it.
	src, err := os.ReadFile("../../db/migrations/202610240059_sahil_hero_height.sql")
	require.NoError(t, err)
	up := strings.SplitN(strings.SplitN(string(src), "-- +goose StatementBegin", 2)[1], "-- +goose StatementEnd", 2)[0]
	for range 2 { // running it again changes nothing
		_, err = e.owner.Exec(ctx, up)
		require.NoError(t, err)
	}

	css := func(id string) string {
		var c string
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT convert_from(b.data, 'UTF8') FROM theme_files f JOIN library_blobs b ON b.sha = f.sha
			WHERE f.store_id = $1 AND f.theme_id = $2 AND f.path = 'assets/base.css'`, e.storeID, id).Scan(&c))
		return c
	}
	assert.Equal(t, string(fixed), css(clean), "the unedited 1.0.0 copy gets exactly the fixed stylesheet")
	assert.Equal(t, before+1, version(clean), "and reloads")
	assert.Equal(t, old, css(edited), "an edited stylesheet stays the merchant's")
	var lib string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT sha FROM library_theme_files WHERE key = 'sahil' AND version = '1.0.0' AND path = 'assets/base.css'`).Scan(&lib))
	assert.Equal(t, themepkg.Sha(fixed), lib, "the library's 1.0.0 copy is fixed too")
}
