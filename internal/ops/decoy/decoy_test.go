package decoy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecoy(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var alerts []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		alerts = append(alerts, string(b))
		mu.Unlock()
	}))
	defer hook.Close()
	cfg := Config{LogPath: filepath.Join(dir, "hits.jsonl"), BanPath: filepath.Join(dir, "banned.txt"), AlertWebhook: hook.URL,
		TarpitBase: 20 * time.Millisecond, TarpitMaxStep: 50 * time.Millisecond}
	s := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.cfg.TarpitBase = 20 * time.Millisecond // keep the test fast

	do := func(method, path, remote, xff string, form url.Values) (int, string) {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req := httptest.NewRequestWithContext(t.Context(), method, "https://ops.sooquna.com"+path, body)
		req.RemoteAddr = remote
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	// A plausible page, never a hint of the real console.
	code, page := do(http.MethodGet, "/superadmin", "127.0.0.1:5000", "198.51.100.20", nil)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, page, `name="password"`)
	assert.NotContains(t, strings.ToLower(page), "sooquna")
	assert.NotContains(t, page, "<script")

	// Credentials never work, the password is never kept, the IP is banned.
	start := time.Now()
	code, page = do(http.MethodPost, "/ops/login", "127.0.0.1:5000", "203.0.113.9", url.Values{"email": {"admin@sooquna.com"}, "password": {"hunter2-secret"}})
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, page, "Invalid email or password.")
	assert.GreaterOrEqual(t, time.Since(start), 20*time.Millisecond, "tarpit")
	logged, err := os.ReadFile(cfg.LogPath)
	require.NoError(t, err)
	assert.NotContains(t, string(logged), "hunter2-secret")
	var last Hit
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &last))
	assert.Equal(t, "203.0.113.9", last.IP, "client from the trusted proxy's X-Forwarded-For")
	assert.Equal(t, "admin@sooquna.com", last.Username)
	assert.Equal(t, 14, last.PasswordLen)
	assert.Len(t, last.PasswordHash, 64)
	assert.True(t, last.Banned)

	// Page views ban only after a few (crawlers, a curious click).
	do(http.MethodGet, "/console", "127.0.0.1:5000", "198.51.100.30", nil)
	do(http.MethodGet, "/console", "127.0.0.1:5000", "198.51.100.30", nil)
	time.Sleep(50 * time.Millisecond)
	banned, _ := os.ReadFile(cfg.BanPath)
	assert.Contains(t, string(banned), "203.0.113.9")
	assert.NotContains(t, string(banned), "198.51.100.30")
	do(http.MethodGet, "/console", "127.0.0.1:5000", "198.51.100.30", nil)
	time.Sleep(50 * time.Millisecond)
	banned, _ = os.ReadFile(cfg.BanPath)
	assert.Contains(t, string(banned), "198.51.100.30")

	// An untrusted peer can't spoof X-Forwarded-For.
	do(http.MethodPost, "/ops", "192.0.2.77:4000", "8.8.8.8", url.Values{"email": {"x"}, "password": {"y"}})
	logged, _ = os.ReadFile(cfg.LogPath)
	lines = strings.Split(strings.TrimSpace(string(logged)), "\n")
	require.NoError(t, json.Unmarshal([]byte(lines[len(lines)-1]), &last))
	assert.Equal(t, "192.0.2.77", last.IP)

	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, alerts)
	assert.Contains(t, strings.Join(alerts, "\n"), "submitted credentials")
}
