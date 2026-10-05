package identity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/platform/cache"
)

// Throttle implements the login lockout model (specs 01 §2):
//   - per account+IP: after 5 failures, a progressive delay (1s, 2s, 4s ... 15min)
//     before the next attempt is accepted. Never a permanent lock (a DoS vector).
//   - per IP: CAPTCHA is required after 3 failures.
//
// Counters decay: they expire 1h after the last failure.
type Throttle struct {
	rc redis.Cmdable
}

const (
	freeFailures  = 5
	captchaAfter  = 3
	maxDelay      = 15 * time.Minute
	failureMemory = time.Hour
)

func NewThrottle(rc redis.Cmdable) *Throttle { return &Throttle{rc: rc} }

func identKey(realm, identifier string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(identifier))))
	return realm + ":" + hex.EncodeToString(sum[:12]) // no raw emails in Valkey
}

func (t *Throttle) failKey(realm, ident, ip string) string {
	return cache.GlobalKey("authfail", identKey(realm, ident), ip)
}
func (t *Throttle) lockKey(realm, ident, ip string) string {
	return cache.GlobalKey("authlock", identKey(realm, ident), ip)
}
func (t *Throttle) ipKey(realm, ip string) string { return cache.GlobalKey("authipfail", realm, ip) }

// Wait returns how long the caller must wait before an attempt for
// identifier from ip is accepted (0 = go ahead).
func (t *Throttle) Wait(ctx context.Context, realm, identifier, ip string) (time.Duration, error) {
	ttl, err := t.rc.PTTL(ctx, t.lockKey(realm, identifier, ip)).Result()
	if err != nil {
		return 0, err
	}
	if ttl > 0 {
		return ttl, nil
	}
	return 0, nil
}

// CaptchaRequired reports whether ip has failed often enough to need a CAPTCHA.
func (t *Throttle) CaptchaRequired(ctx context.Context, realm, ip string) (bool, error) {
	n, err := t.rc.Get(ctx, t.ipKey(realm, ip)).Int()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return n >= captchaAfter, err
}

// Failure records a failed attempt and returns the delay now imposed.
func (t *Throttle) Failure(ctx context.Context, realm, identifier, ip string) (time.Duration, error) {
	fk := t.failKey(realm, identifier, ip)
	pipe := t.rc.TxPipeline()
	n := pipe.Incr(ctx, fk)
	pipe.Expire(ctx, fk, failureMemory)
	ik := t.ipKey(realm, ip)
	pipe.Incr(ctx, ik)
	pipe.Expire(ctx, ik, failureMemory)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	delay := DelayAfter(int(n.Val()))
	if delay > 0 {
		if err := t.rc.Set(ctx, t.lockKey(realm, identifier, ip), 1, delay).Err(); err != nil {
			return 0, err
		}
	}
	return delay, nil
}

// Success clears the account+IP counter (the IP CAPTCHA counter decays on its own).
func (t *Throttle) Success(ctx context.Context, realm, identifier, ip string) error {
	return t.rc.Del(ctx, t.failKey(realm, identifier, ip), t.lockKey(realm, identifier, ip)).Err()
}

// DelayAfter returns the lockout after n consecutive failures.
func DelayAfter(n int) time.Duration {
	if n < freeFailures {
		return 0
	}
	exp := n - freeFailures
	if exp > 10 {
		return maxDelay
	}
	d := time.Second << exp
	if d > maxDelay {
		return maxDelay
	}
	return d
}
