// Package meilitest starts one real Meilisearch container per test binary.
// Each New call gets its own index prefix, so tests don't see each other's
// documents.
package meilitest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sooquna/sooquna/internal/platform/meili"
)

// Image matches deploy/compose.
const Image = "getmeili/meilisearch:v1.55.0"

const masterKey = "test-master-key-0123456789abcdef"

var (
	once     sync.Once
	url      string
	startErr error
	next     atomic.Int32
)

// New returns a client and a unique index prefix ("t3_").
func New(t testing.TB) (*meili.Client, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: skipped with -short")
	}
	once.Do(func() { startErr = start() })
	if startErr != nil {
		t.Fatalf("meilitest: %v", startErr)
	}
	return meili.New(url, masterKey), fmt.Sprintf("t%d_", next.Add(1))
}

func start() error {
	ctx := context.Background()
	ctr, err := testcontainers.Run(ctx, Image,
		testcontainers.WithExposedPorts("7700/tcp"),
		testcontainers.WithEnv(map[string]string{"MEILI_MASTER_KEY": masterKey, "MEILI_NO_ANALYTICS": "true", "MEILI_ENV": "development"}),
		testcontainers.WithWaitStrategy(wait.ForHTTP("/health").WithPort("7700/tcp").WithStartupTimeout(time.Minute)),
	)
	if err != nil {
		return err
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		return err
	}
	port, err := ctr.MappedPort(ctx, "7700/tcp")
	if err != nil {
		return err
	}
	url = "http://" + host + ":" + port.Port()
	return nil
}
