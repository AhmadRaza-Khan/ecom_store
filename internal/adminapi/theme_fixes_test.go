package adminapi

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Migration 202611040066 brings the sticky cart bar and slideshow fixes to
// installed themes the merchant edited: the merchant's other changes stay,
// the fix lands once (running it again changes nothing), and a copy that
// already has it is left alone.
func TestThemeStickySlideshowFixesReachEditedThemes(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	owner := plain(e.ownerID)

	const oldJS = "      new IntersectionObserver(([e]) => { this.hidden = e.isIntersecting || e.boundingClientRect.top > 0; }).observe(target);"
	const fixCSS = ".slideshow .banner__content { align-items: center; }"
	read := func(theme, p string) string {
		b, err := os.ReadFile("../../themes/" + theme + "/" + p)
		require.NoError(t, err)
		return string(b)
	}
	install := func(key string) string {
		status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": key})
		require.Equal(t, http.StatusCreated, status, "%v", th)
		return th["id"].(string)
	}
	edit := func(theme, path, content string) {
		sha := themepkg.Sha([]byte(content))
		_, err := e.owner.Exec(ctx, `INSERT INTO theme_blobs (store_id, sha, size, data) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, e.storeID, sha, len(content), []byte(content))
		require.NoError(t, err)
		_, err = e.owner.Exec(ctx, `UPDATE theme_files SET sha = $1, size = $2, library = false WHERE store_id = $3 AND theme_id = $4 AND path = $5`,
			sha, len(content), e.storeID, theme, path)
		require.NoError(t, err)
	}
	file := func(theme, path string) string {
		var content string
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT convert_from(coalesce(b.data, l.data), 'UTF8') FROM theme_files f
			LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
			LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
			WHERE f.store_id = $1 AND f.theme_id = $2 AND f.path = $3`, e.storeID, theme, path).Scan(&content))
		return content
	}
	// As the themes shipped before the fix: the merchant edited both files.
	unfix := func(theme string) (js, css string) {
		js, css = read(theme, "assets/theme.js"), read(theme, "assets/base.css")
		start := strings.Index(js, "      const update = (r = target.getBoundingClientRect())")
		end := strings.Index(js, "{ passive: true });") + len("{ passive: true });")
		require.Positive(t, start)
		css = strings.Replace(css, "\n/* Slides: the content sits in the middle of the slide at its natural height\n   (a slide has no position class, so its box stretched over the slide and the\n   button grew tall). */\n.slideshow .banner__content { align-items: center; }\n.banner__box { align-content: start; }", "", 1)
		require.NotContains(t, css, fixCSS)
		return js[:start] + oldJS + js[end:], css
	}
	sahil, sufra, clean := install("sahil"), install("sufra"), install("sahil")
	for theme, key := range map[string]string{sahil: "sahil", sufra: "sufra"} {
		js, css := unfix(key)
		edit(theme, "assets/theme.js", "/* my tracking */\n"+js)
		edit(theme, "assets/base.css", "/* my brand */\n"+css)
	}
	cleanCSS := file(clean, "assets/base.css")

	src, err := os.ReadFile("../../db/migrations/202611040066_theme_sticky_slideshow_fixes.sql")
	require.NoError(t, err)
	up := strings.SplitN(strings.SplitN(string(src), "-- +goose StatementBegin", 2)[1], "-- +goose StatementEnd", 2)[0]
	for range 2 { // running it again changes nothing
		_, err = e.owner.Exec(ctx, up)
		require.NoError(t, err)
	}

	for theme, key := range map[string]string{sahil: "sahil", sufra: "sufra"} {
		assert.Equal(t, "/* my tracking */\n"+read(key, "assets/theme.js"), file(theme, "assets/theme.js"), "%s: the sticky bar fix, the merchant's edit kept", key)
		css := file(theme, "assets/base.css")
		assert.Equal(t, "/* my brand */\n"+read(key, "assets/base.css"), css, "%s: the slideshow fix", key)
		assert.Equal(t, 1, strings.Count(css, fixCSS), "%s: added once", key)
	}
	assert.Equal(t, cleanCSS, file(clean, "assets/base.css"), "a copy that already has the fix is left alone")
}
