package controls

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/platform/netsafe"
)

func TestSafeBrowsingLookup(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "k123", r.URL.Query().Get("key"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/listed" {
			_, _ = w.Write([]byte(`{"matches":[{"threatType":"SOCIAL_ENGINEERING","threat":{"url":"https://bad.example/"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := NewService(nil, slog.New(slog.DiscardHandler))
	s.SetSafeBrowsing("k123")
	s.sbHTTP = netsafe.New(netsafe.Options{Timeout: 5 * time.Second, AllowPrivate: true, AnyPort: true})

	s.sbURL = srv.URL + "/clean"
	threats, err := s.safeBrowsing(context.Background(), "shop.example")
	require.NoError(t, err)
	assert.Empty(t, threats)
	entries := got["threatInfo"].(map[string]any)["threatEntries"].([]any)
	assert.Equal(t, "http://shop.example/", entries[0].(map[string]any)["url"])
	assert.Equal(t, "https://shop.example/", entries[1].(map[string]any)["url"])

	s.sbURL = srv.URL + "/listed"
	threats, err = s.safeBrowsing(context.Background(), "bad.example")
	require.NoError(t, err)
	assert.Equal(t, []string{"SOCIAL_ENGINEERING"}, threats)

	// No key: nothing runs.
	off := NewService(nil, slog.New(slog.DiscardHandler))
	off.ScreenDomain(context.Background(), [16]byte{}, "x.example")
}
