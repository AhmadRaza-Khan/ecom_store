package identity

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/platform/errs"
)

func TestHasher(t *testing.T) {
	h := NewHasher(FastArgon2)
	enc := h.Hash("correct horse battery staple")
	assert.True(t, strings.HasPrefix(enc, "$argon2id$v=19$m=1024,t=1,p=1$"))

	ok, rehash, err := h.Verify("correct horse battery staple", enc)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, rehash)

	ok, _, err = h.Verify("wrong", enc)
	require.NoError(t, err)
	assert.False(t, ok)

	// Stronger parameters: correct password verifies and asks for a rehash.
	stronger := NewHasher(Argon2Params{MemoryKiB: 2048, Iterations: 1, Parallelism: 1})
	ok, rehash, err = stronger.Verify("correct horse battery staple", enc)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, rehash)

	for _, bad := range []string{"", "plain", "$argon2i$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA", "$argon2id$v=19$m=x$a$b"} {
		_, _, err := h.Verify("x", bad)
		assert.ErrorIs(t, err, errMalformedHash, bad)
	}
}

type fakeBreaches struct {
	breached map[string]bool
	err      error
}

func (f fakeBreaches) Breached(_ context.Context, pw string) (bool, error) {
	return f.breached[pw], f.err
}

func TestPasswordPolicy(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	p := &PasswordPolicy{Breaches: fakeBreaches{breached: map[string]bool{"Tr0ub4dor&3-horse-x": true}}, Log: log}

	codeOf := func(err error) string {
		var e *errs.Error
		if errors.As(err, &e) && len(e.Fields) > 0 {
			return e.Fields[0].Code
		}
		return ""
	}
	assert.Equal(t, "too_short", codeOf(p.Check(ctx, "short")))
	assert.Equal(t, "too_long", codeOf(p.Check(ctx, strings.Repeat("a", 257))))
	assert.Equal(t, "too_weak", codeOf(p.Check(ctx, "password123")))
	assert.Equal(t, "too_weak", codeOf(p.Check(ctx, "ahmad.qatar2026", "ahmad.qatar2026@example.com")))
	assert.Equal(t, "breached", codeOf(p.Check(ctx, "Tr0ub4dor&3-horse-x")))
	assert.NoError(t, p.Check(ctx, "velvet-otter-sings-at-dawn"))

	// Breach API down: fail open.
	p.Breaches = fakeBreaches{err: errors.New("timeout")}
	assert.NoError(t, p.Check(ctx, "velvet-otter-sings-at-dawn"))
}

func TestHIBPClient(t *testing.T) {
	// SHA-1("password") = 5BAA61E4C9B93F3F0682250B6CF8331B7EE68FD8
	body := "0000000000000000000000000000000000A:0\r\n1E4C9B93F3F0682250B6CF8331B7EE68FD8:9659365\r\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "true", r.Header.Get("Add-Padding"))
		if r.URL.Path != "/range/5BAA6" {
			_, _ = io.WriteString(w, "0000000000000000000000000000000000A:0\r\n")
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	h := &HIBP{Client: srv.Client(), BaseURL: srv.URL}

	got, err := h.Breached(context.Background(), "password")
	require.NoError(t, err)
	assert.True(t, got)

	got, err = h.Breached(context.Background(), "velvet-otter-sings-at-dawn")
	require.NoError(t, err)
	assert.False(t, got, "padding entries (count 0) never match")
}
