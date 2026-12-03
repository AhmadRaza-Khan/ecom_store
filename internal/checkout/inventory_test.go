package checkout

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The checkout pages load only inventoried scripts, each exactly as approved,
// and the CSP lets nothing else run (PCI DSS 6.4.3, 11.6.1). A changed or new
// script fails here: update script-inventory.json in a reviewed commit.
func TestCheckoutScriptInventory(t *testing.T) {
	raw, err := os.ReadFile("script-inventory.json")
	require.NoError(t, err)
	var inv struct {
		Scripts []struct{ Src, File, Purpose, SHA256 string }
	}
	require.NoError(t, json.Unmarshal(raw, &inv))
	approved := map[string]string{}
	for _, s := range inv.Scripts {
		require.NotEmpty(t, s.Purpose, s.Src)
		b, err := fs.ReadFile(staticFS, s.File)
		require.NoError(t, err, s.File)
		sum := sha256.Sum256(b)
		assert.Equal(t, s.SHA256, hex.EncodeToString(sum[:]), "%s changed: review it, then update its sha256 in script-inventory.json", s.File)
		approved[s.Src] = s.File
	}

	// Every <script> in the templates is inventoried; none is inline. JSON
	// data blocks (type="application/json") never run.
	tag := regexp.MustCompile(`<script\b[^>]*>`)
	src := regexp.MustCompile(`\ssrc="([^"?]+)`)
	err = fs.WalkDir(templatesFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(templatesFS, path)
		if err != nil {
			return err
		}
		for _, m := range tag.FindAllString(string(b), -1) {
			if strings.Contains(m, `type="application/json"`) {
				continue
			}
			s := src.FindStringSubmatch(m)
			if assert.NotNil(t, s, "%s: inline script %q", path, m) {
				assert.Contains(t, approved, s[1], "%s: script %s isn't in script-inventory.json", path, s[1])
			}
		}
		return nil
	})
	require.NoError(t, err)

	// And the browser enforces it.
	rec := httptest.NewRecorder()
	pageHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	csp := rec.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "script-src 'self';")
	assert.NotContains(t, strings.ToLower(csp), "unsafe-inline")
	assert.NotContains(t, strings.ToLower(csp), "unsafe-eval")
	// The worker extensions run in: no network, scripts from the store only.
	assert.Equal(t, "default-src 'none'; script-src 'self'", WorkerCSP)
}
