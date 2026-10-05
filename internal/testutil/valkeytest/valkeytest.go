// Package valkeytest starts one real Valkey container per test binary. Each New
// call gets its own logical database (flushed first), so tests don't share keys.
package valkeytest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image matches deploy/compose.
const Image = "valkey/valkey:8-alpine"

var (
	once     sync.Once
	addr     string
	startErr error
	nextDB   atomic.Int32
)

// New returns a client on a fresh logical database (Valkey has 16 by default).
func New(t testing.TB) *redis.Client {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: skipped with -short")
	}
	once.Do(func() { startErr = start() })
	if startErr != nil {
		t.Fatalf("valkeytest: %v", startErr)
	}
	n := int(nextDB.Add(1) % 16)
	c := redis.NewClient(&redis.Options{Addr: addr, DB: n})
	if err := c.FlushDB(context.Background()).Err(); err != nil {
		t.Fatalf("valkeytest: flush: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func start() error {
	ctx := context.Background()
	ctr, err := testcontainers.Run(ctx, Image,
		testcontainers.WithExposedPorts("6379/tcp"),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("6379/tcp").WithStartupTimeout(60*time.Second)),
	)
	if err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		return err
	}
	port, err := ctr.MappedPort(ctx, "6379/tcp")
	if err != nil {
		return err
	}
	addr = fmt.Sprintf("%s:%s", host, port.Port())
	return nil
}
