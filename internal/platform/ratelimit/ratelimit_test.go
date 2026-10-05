package ratelimit

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

func TestTokenBucket(t *testing.T) {
	ctx := context.Background()
	l := New(valkeytest.New(t))
	clock := time.Unix(1_800_000_000, 0)
	l.now = func() time.Time { return clock }
	lim := Limit{Rate: 1, Burst: 3}

	for i := range 3 {
		r, err := l.Allow(ctx, "g:rl:test:a", lim)
		require.NoError(t, err)
		assert.True(t, r.Allowed, "request %d within burst", i)
	}
	r, err := l.Allow(ctx, "g:rl:test:a", lim)
	require.NoError(t, err)
	assert.False(t, r.Allowed)
	assert.Equal(t, time.Second, r.RetryAfter)

	// Separate keys are independent.
	r, err = l.Allow(ctx, "g:rl:test:b", lim)
	require.NoError(t, err)
	assert.True(t, r.Allowed)

	// Refill after time passes.
	clock = clock.Add(1500 * time.Millisecond)
	r, err = l.Allow(ctx, "g:rl:test:a", lim)
	require.NoError(t, err)
	assert.True(t, r.Allowed)
	r, err = l.Allow(ctx, "g:rl:test:a", lim)
	require.NoError(t, err)
	assert.False(t, r.Allowed)
}

// 1000 attempts per minute from one source are throttled to the configured rate
// (specs 01 §9 brute-force criterion, at the limiter level).
func TestThrottlesBurstOfAttempts(t *testing.T) {
	ctx := context.Background()
	l := New(valkeytest.New(t))
	start := time.Unix(1_800_000_000, 0)
	lim := PerMinute(20, 10)
	allowed := 0
	for i := range 1000 {
		at := start.Add(time.Duration(i) * 60 * time.Millisecond) // 1000 over 60s
		l.now = func() time.Time { return at }
		r, err := l.Allow(ctx, "g:rl:login:ip:203.0.113.9", lim)
		require.NoError(t, err)
		if r.Allowed {
			allowed++
		}
	}
	assert.LessOrEqual(t, allowed, 31, "burst + 60s of refill")
	assert.GreaterOrEqual(t, allowed, 29)
}
