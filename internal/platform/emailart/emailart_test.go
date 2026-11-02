package emailart

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every email type in the two catalogs has a header picture, and every
// picture exists in both inks.
func TestEveryEmailHasAPicture(t *testing.T) {
	for cat, prefix := range map[string]string{"../../identity/locales/en.json": "email.", "../../notify/locales/en.json": ""} {
		raw, err := os.ReadFile(cat)
		require.NoError(t, err)
		var keys map[string]any
		require.NoError(t, json.Unmarshal(raw, &keys))
		for k := range keys {
			typ, ok := strings.CutSuffix(strings.TrimPrefix(k, prefix), ".subject")
			if !ok {
				continue
			}
			assert.NotEmpty(t, Header(typ, Brand), "%s (%s) has no header picture", typ, cat)
		}
	}
	for typ, p := range pictures {
		for _, ink := range []string{"light", "dark"} {
			_, err := files.ReadFile("img/" + p + "-" + ink + ".png")
			assert.NoError(t, err, "%s: %s-%s.png", typ, p, ink)
		}
	}
	_, err := files.ReadFile("img/" + Logo)
	assert.NoError(t, err)
}

// White art on dark bands, ink on light ones.
func TestInk(t *testing.T) {
	for band, want := range map[string]string{
		Brand: "light", "#1c1917": "light", "#2563eb": "light", "#15803d": "light",
		"#ffffff": "dark", "#f5d76e": "dark", "#fde68a": "dark", "#a7f3d0": "dark",
		"": "light", "red": "light", "#zzzzzz": "light",
	} {
		assert.Equal(t, want, Ink(band), band)
	}
	assert.Equal(t, "bag-dark.png", Header("order_confirmation", "#ffffff"))
	assert.Empty(t, Header("nope", Brand))
	assert.Equal(t, "https://api.sooquna.com/email-art/bag-light.png?v="+Version, URL("https://api.sooquna.com/", "bag-light.png"))
	assert.Empty(t, URL("", "bag-light.png"), "no API URL: no pictures")
}

func TestHandler(t *testing.T) {
	h := Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/email-art/truck-light.png?v=1", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.Header().Get("Cache-Control"), "immutable")
	for _, p := range []string{"/email-art/nope.png", "/email-art/../emailart.go", "/email-art/"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, p, nil))
		assert.Equal(t, http.StatusNotFound, rec.Code, p)
	}
}
