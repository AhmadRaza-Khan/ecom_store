package otel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScrub(t *testing.T) {
	tests := []struct{ in, want string }{
		{"contact ahmad.k+shop@example.com.qa now", "contact [email] now"},
		{"call +974 5555 1234", "call [phone]"},
		{"call 55551234 today", "call [phone] today"},
		{"phone +97455551234", "phone [phone]"},
		{"card 4111 1111 1111 1111 declined", "card [card] declined"},
		{"card 4111-1111-1111-1111", "card [card]"},
		{"card 4111111111111111", "card [card]"},
		{"Authorization: Bearer abc.DEF-123_xyz==", "Authorization: Bearer [token]"},
		{"tok eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig-part_1", "tok [jwt]"},
		// must be preserved
		{"store 01926f3e-1234-7abc-8def-123456789012 ok", "store 01926f3e-1234-7abc-8def-123456789012 ok"},
		{"store 12345678-1234-7234-8234-123456789012", "store 12345678-1234-7234-8234-123456789012"},
		{"at 2026-10-05T11:30:00Z", "at 2026-10-05T11:30:00Z"},
		{"order #1001 took 1500ms", "order #1001 took 1500ms"},
		{"ip 192.168.100.200", "ip 192.168.100.200"},
		{"", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, Scrub(tt.in), tt.in)
	}
}

func TestIsSensitiveKey(t *testing.T) {
	for _, k := range []string{"password", "Authorization", "req.cookie", "access_token", "CVV"} {
		assert.True(t, IsSensitiveKey(k), k)
	}
	for _, k := range []string{"store_id", "token_type", "route"} {
		assert.False(t, IsSensitiveKey(k), k)
	}
}

func TestLoggerScrubsAndAddsContext(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, LogOptions{Service: "test", Level: slog.LevelDebug})
	ctx := WithLogAttrs(context.Background(), slog.String("request_id", "req-1"))
	ctx = WithLogAttrs(ctx, slog.String("store_id", "s-1"))

	log.InfoContext(ctx, "signup by user@example.com",
		slog.String("password", "hunter2"),
		slog.Group("http", slog.String("authorization", "Bearer x"), slog.String("q", "phone 55551234")),
		slog.Any("error", errors.New("smtp rejected user@example.com")),
		slog.Int("count", 55551234),
	)

	var rec map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	assert.Equal(t, "signup by [email]", rec["msg"])
	assert.Equal(t, Redacted, rec["password"])
	assert.Equal(t, "smtp rejected [email]", rec["error"])
	assert.Equal(t, "req-1", rec["request_id"])
	assert.Equal(t, "s-1", rec["store_id"])
	assert.Equal(t, "test", rec["service"])
	assert.EqualValues(t, 55551234, rec["count"]) // numbers are not PII-scanned
	group := rec["http"].(map[string]any)
	assert.Equal(t, Redacted, group["authorization"])
	assert.Equal(t, "phone [phone]", group["q"])
	assert.NotContains(t, buf.String(), "user@example.com")
	assert.NotContains(t, buf.String(), "hunter2")
}
