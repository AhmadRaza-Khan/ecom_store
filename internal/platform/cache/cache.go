// Package cache wraps the Valkey (Redis-compatible) client.
package cache

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
)

// Connect opens a traced Valkey client from a redis:// URL and verifies connectivity.
func Connect(ctx context.Context, url string) (*redis.Client, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("cache: parse url: %w", err)
	}
	c := redis.NewClient(opts)
	if err := redisotel.InstrumentTracing(c); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("cache: tracing: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Ping(pctx).Err(); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("cache: ping: %w", err)
	}
	return c, nil
}
