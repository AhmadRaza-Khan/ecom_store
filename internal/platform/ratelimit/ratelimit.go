// Package ratelimit implements token-bucket rate limits in Valkey, shared by all
// app nodes. Keys are global ("g:rl:...") or per store ("s:{store_id}:rl:...").
package ratelimit

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/redis/go-redis/v9"
)

// Limit allows Burst requests at once, refilled at Rate per second.
type Limit struct {
	Rate  float64
	Burst int
}

// PerMinute is a convenience: n requests per minute with a burst of b.
func PerMinute(n, burst int) Limit { return Limit{Rate: float64(n) / 60, Burst: burst} }

type Result struct {
	Allowed    bool
	Remaining  int
	RetryAfter time.Duration // when not allowed: time until one token is available
}

// tokenBucket atomically refills, then takes one token. State is a hash
// {tokens, ts}; the key expires once the bucket would be full again.
var tokenBucket = redis.NewScript(`
local rate  = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local now   = tonumber(ARGV[3])
local cost  = tonumber(ARGV[4])
local s = redis.call('HMGET', KEYS[1], 'tokens', 'ts')
local tokens = tonumber(s[1]) or burst
local ts     = tonumber(s[2]) or now
tokens = math.min(burst, tokens + math.max(0, now - ts) * rate)
local allowed = 0
local retry = 0
if tokens >= cost then
  tokens = math.min(burst, tokens - cost)
  allowed = 1
else
  retry = (cost - tokens) / rate
end
redis.call('HSET', KEYS[1], 'tokens', tokens, 'ts', now)
redis.call('PEXPIRE', KEYS[1], math.ceil((burst / rate) * 1000) + 1000)
return {allowed, tostring(tokens), tostring(retry)}
`)

type Limiter struct {
	rc  redis.Scripter
	now func() time.Time
}

func New(rc redis.Scripter) *Limiter { return &Limiter{rc: rc, now: time.Now} }

// Allow takes one token from the bucket at key. Callers decide whether a Valkey
// error should fail open (most endpoints) or closed.
func (l *Limiter) Allow(ctx context.Context, key string, lim Limit) (Result, error) {
	if lim.Rate <= 0 || lim.Burst <= 0 {
		return Result{}, fmt.Errorf("ratelimit: invalid limit %+v", lim)
	}
	now := float64(l.now().UnixMicro()) / 1e6
	res, err := tokenBucket.Run(ctx, l.rc, []string{key}, lim.Rate, lim.Burst, now, 1).Slice()
	if err != nil {
		return Result{}, fmt.Errorf("ratelimit: %w", err)
	}
	allowed, _ := res[0].(int64)
	var tokens, retry float64
	_, _ = fmt.Sscan(res[1].(string), &tokens)
	_, _ = fmt.Sscan(res[2].(string), &retry)
	return Result{
		Allowed:    allowed == 1,
		Remaining:  int(math.Floor(tokens)),
		RetryAfter: time.Duration(math.Ceil(retry*1000)) * time.Millisecond,
	}, nil
}

// Take takes cost tokens at once (a GraphQL query's cost); a negative cost
// gives tokens back, up to the burst.
func (l *Limiter) Take(ctx context.Context, key string, lim Limit, cost float64) (Result, error) {
	if lim.Rate <= 0 || lim.Burst <= 0 {
		return Result{}, fmt.Errorf("ratelimit: invalid limit %+v", lim)
	}
	now := float64(l.now().UnixMicro()) / 1e6
	res, err := tokenBucket.Run(ctx, l.rc, []string{key}, lim.Rate, lim.Burst, now, cost).Slice()
	if err != nil {
		return Result{}, fmt.Errorf("ratelimit: %w", err)
	}
	allowed, _ := res[0].(int64)
	var tokens, retry float64
	_, _ = fmt.Sscan(res[1].(string), &tokens)
	_, _ = fmt.Sscan(res[2].(string), &retry)
	return Result{Allowed: allowed == 1, Remaining: int(math.Floor(tokens)), RetryAfter: time.Duration(math.Ceil(retry*1000)) * time.Millisecond}, nil
}
