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

// Migration 202610280060 brings the accessibility fixes (and Sahil's hero fix)
// to every installed copy, edited ones included: only the original lines
// change, the merchant's other edits stay, a line the merchant rewrote is
// left alone, and the edit lands in the file's history.
func TestThemeA11yFixReachesEditedThemes(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	owner := plain(e.ownerID)

	const oldHeader = `data-cart-toggle aria-label="{{ 'sections.cart.title' | t }}">`
	const oldCard = `<a href="{{ product.url }}" class="card__media" aria-label="{{ product.title }}">`
	const oldBanner = ".banner__media { position: relative; }"
	read := func(p string) string {
		b, err := os.ReadFile("../../themes/sahil/" + p)
		require.NoError(t, err)
		return string(b)
	}
	fixedHeader, fixedCard, fixedCSS := read("sections/header.liquid"), read("snippets/product-card.liquid"), read("assets/base.css")
	newHeader := "data-cart-toggle>\n        <span class=\"visually-hidden\">{{ 'sections.cart.title' | t }}</span>"
	require.Contains(t, fixedHeader, newHeader)
	header := strings.Replace(fixedHeader, newHeader, oldHeader, 1) // as Sahil shipped it
	card := strings.Replace(fixedCard, `class="card__media" tabindex="-1" aria-hidden="true">`, `class="card__media" aria-label="{{ product.title }}">`, 1)
	require.Contains(t, card, oldCard)

	install := func() string {
		status, th := e.do(owner, http.MethodPost, e.store("/themes"), map[string]any{"library_key": "sahil"})
		require.Equal(t, http.StatusCreated, status, "%v", th)
		return th["id"].(string)
	}
	edited, rewritten, clean := install(), install(), install()

	// The merchant's own copy of a file.
	edit := func(theme, path, content string) {
		sha := themepkg.Sha([]byte(content))
		_, err := e.owner.Exec(ctx, `INSERT INTO theme_blobs (store_id, sha, size, data) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, e.storeID, sha, len(content), []byte(content))
		require.NoError(t, err)
		_, err = e.owner.Exec(ctx, `UPDATE theme_files SET sha = $1, size = $2, library = false WHERE store_id = $3 AND theme_id = $4 AND path = $5`,
			sha, len(content), e.storeID, theme, path)
		require.NoError(t, err)
	}
	mine := "{%- comment -%}my announcement tweak{%- endcomment -%}\n"
	edit(edited, "sections/header.liquid", mine+header)
	edit(edited, "assets/base.css", "/* my brand */\n"+strings.Replace(fixedCSS,
		"/* The picture fills the banner; the height setting sizes it (a tall or\n   portrait image, or the placeholder, never stretches the hero). */\n.banner__media { position: absolute; inset: 0; overflow: hidden; }", oldBanner, 1))
	ownCart := strings.Replace(header, oldHeader, `data-cart-toggle aria-label="Basket">`, 1)
	edit(rewritten, "sections/header.liquid", ownCart)

	// An unedited copy of an older Sahil whose card is the original.
	cardSha := themepkg.Sha([]byte(card))
	_, err := e.owner.Exec(ctx, `INSERT INTO library_blobs (sha, size, data) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, cardSha, len(card), []byte(card))
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO library_themes (key, version, name, manifest, is_default, latest) VALUES ('sahil', '0.9.0', 'Sahil', '{}', false, false)`)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `INSERT INTO library_theme_files (key, version, path, sha, size) VALUES ('sahil', '0.9.0', 'snippets/product-card.liquid', $1, $2)`, cardSha, len(card))
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE themes SET library_version = '0.9.0' WHERE store_id = $1 AND id = $2`, e.storeID, clean)
	require.NoError(t, err)
	_, err = e.owner.Exec(ctx, `UPDATE theme_files SET sha = $1, size = $2 WHERE store_id = $3 AND theme_id = $4 AND path = 'snippets/product-card.liquid'`, cardSha, len(card), e.storeID, clean)
	require.NoError(t, err)

	version := func(id string) (v int) {
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT version FROM themes WHERE store_id = $1 AND id = $2`, e.storeID, id).Scan(&v))
		return v
	}
	before := map[string]int{edited: version(edited), rewritten: version(rewritten), clean: version(clean)}

	src, err := os.ReadFile("../../db/migrations/202610280060_theme_a11y_fixes.sql")
	require.NoError(t, err)
	up := strings.SplitN(strings.SplitN(string(src), "-- +goose StatementBegin", 2)[1], "-- +goose StatementEnd", 2)[0]
	for range 2 { // running it again changes nothing
		_, err = e.owner.Exec(ctx, up)
		require.NoError(t, err)
	}

	file := func(theme, path string) (content string, library bool) {
		require.NoError(t, e.owner.QueryRow(ctx, `SELECT convert_from(coalesce(b.data, l.data), 'UTF8'), f.library FROM theme_files f
			LEFT JOIN theme_blobs b ON NOT f.library AND b.store_id = f.store_id AND b.sha = f.sha
			LEFT JOIN library_blobs l ON f.library AND l.sha = f.sha
			WHERE f.store_id = $1 AND f.theme_id = $2 AND f.path = $3`, e.storeID, theme, path).Scan(&content, &library))
		return content, library
	}

	got, lib := file(edited, "sections/header.liquid")
	assert.Equal(t, mine+fixedHeader, got, "the fix, and the merchant's own edit kept")
	assert.False(t, lib)
	got, _ = file(edited, "assets/base.css")
	assert.Equal(t, "/* my brand */\n"+fixedCSS, got, "the hero fix reaches an edited stylesheet")
	assert.Equal(t, before[edited]+1, version(edited), "the theme reloads, once")

	var versions []string
	rows, err := e.owner.Query(ctx, `SELECT author FROM theme_file_versions WHERE store_id = $1 AND theme_id = $2 AND path = 'sections/header.liquid' ORDER BY created_at`, e.storeID, edited)
	require.NoError(t, err)
	for rows.Next() {
		var a string
		require.NoError(t, rows.Scan(&a))
		versions = append(versions, a)
	}
	require.NoError(t, rows.Err())
	assert.Len(t, versions, 2, "what the merchant had, then the fix: both in Older versions")

	got, _ = file(rewritten, "sections/header.liquid")
	assert.Equal(t, ownCart, got, "a line the merchant rewrote stays theirs")
	assert.Equal(t, before[rewritten], version(rewritten))

	got, lib = file(clean, "snippets/product-card.liquid")
	assert.Equal(t, fixedCard, got, "an unedited older copy gets exactly the fixed file")
	assert.True(t, lib, "still the library's shared file")
	assert.Equal(t, before[clean]+1, version(clean))
}
