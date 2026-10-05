package netsafe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowed(t *testing.T) {
	for _, s := range []string{"169.254.169.254", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "0.0.0.0",
		"::1", "fe80::1", "fc00::1", "100.64.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "224.0.0.1"} {
		assert.False(t, Allowed(netip.MustParseAddr(s)), s)
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		assert.True(t, Allowed(netip.MustParseAddr(s)), s)
	}
}

// SSRF acceptance (specs 24 §8): metadata and internal addresses are refused,
// whether given as IPs or hostnames, and on any port.
func TestFetchBlocksInternal(t *testing.T) {
	ctx := context.Background()
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "secret")
	}))
	defer internal.Close()
	c := New(Options{AnyPort: true}) // even with any port allowed, internal IPs are refused at dial time

	for _, u := range []string{
		"http://169.254.169.254/latest/meta-data/",
		internal.URL,
		"http://127.0.0.1/",
		"http://localhost/",
		"http://[::1]/",
		"http://10.0.0.5/",
		"file:///etc/passwd",
		"gopher://example.com/",
		"http://user:pass@example.com/",
	} {
		_, _, err := c.Fetch(ctx, u, 1<<20)
		require.Error(t, err, u)
		assert.True(t, errors.Is(err, ErrBlocked), "%s: %v", u, err)
	}
	_, _, err := New(Options{}).Fetch(ctx, "http://example.com:6379/", 1<<20)
	assert.True(t, errors.Is(err, ErrBlocked), "unusual ports refused: %v", err)
}

// A redirect is re-checked: a test server (reachable only with AllowPrivate)
// redirecting to a forbidden scheme is refused.
func TestRedirectsRechecked(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
	}))
	defer srv.Close()
	_, _, err := New(Options{AllowPrivate: true, AnyPort: true}).Fetch(context.Background(), srv.URL, 1<<20)
	assert.True(t, errors.Is(err, ErrBlocked), "%v", err)
}

func TestFetchSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chunked") {
			w.(http.Flusher).Flush() // no Content-Length: the limit is enforced while reading
		}
		_, _ = w.Write(make([]byte, 2048))
	}))
	defer srv.Close()
	c := New(Options{AllowPrivate: true, AnyPort: true})
	for _, path := range []string{"/sized", "/chunked"} {
		_, _, err := c.Fetch(context.Background(), srv.URL+path, 1024)
		assert.ErrorIs(t, err, ErrTooLarge, path)
	}
	body, _, err := c.Fetch(context.Background(), srv.URL+"/sized", 4096)
	require.NoError(t, err)
	assert.Len(t, body, 2048)
}
