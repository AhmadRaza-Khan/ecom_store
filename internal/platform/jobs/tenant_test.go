package jobs_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/testutil/pgtest"
)

type countKeysArgs struct {
	jobs.Store
}

func (countKeysArgs) Kind() string { return "test.count_keys" }

// Tenant jobs are enqueued transactionally and executed inside their store's
// RLS context, seeing only that store's rows.
func TestStoreJobRunsInStoreContext(t *testing.T) {
	ctx := context.Background()
	tdb := pgtest.New(t)
	pool, err := db.Connect(ctx, tdb.AppURL, db.Options{})
	require.NoError(t, err)
	defer pool.Close()
	app := db.NewTenantDB(pool)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	storeA, storeB := ids.New(), ids.New()
	for _, s := range []struct {
		id uuid.UUID
		n  int
	}{{storeA, 2}, {storeB, 5}} {
		require.NoError(t, app.WithStore(ctx, s.id, func(tx db.TenantTx) error {
			for i := range s.n {
				if _, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (store_id, key, request_hash) VALUES ($1, $2, '\x00')`,
					s.id, fmt.Sprintf("k%d", i)); err != nil {
					return err
				}
			}
			return nil
		}))
	}

	seen := make(chan int, 1)
	workers := river.NewWorkers()
	jobs.AddStoreWorker(workers, app, func(ctx context.Context, tx db.TenantTx, job *river.Job[countKeysArgs]) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM idempotency_keys`).Scan(&n); err != nil {
			return err
		}
		seen <- n
		return nil
	})
	client, err := jobs.NewWorkerClient(pool, log, jobs.WorkerOptions{Workers: workers, MaxWorkers: 2})
	require.NoError(t, err)
	require.NoError(t, client.Start(ctx))
	defer func() { _ = client.Stop(context.WithoutCancel(ctx)) }()

	// Mismatched store is refused.
	err = app.WithStore(ctx, storeA, func(tx db.TenantTx) error {
		_, err := jobs.InsertForStore(ctx, client, tx, countKeysArgs{jobs.Store{ID: storeB}}, nil)
		return err
	})
	assert.ErrorContains(t, err, "does not match transaction store")

	require.NoError(t, app.WithStore(ctx, storeA, func(tx db.TenantTx) error {
		_, err := jobs.InsertForStore(ctx, client, tx, countKeysArgs{jobs.Store{ID: storeA}}, nil)
		return err
	}))
	select {
	case n := <-seen:
		assert.Equal(t, 2, n, "job must only see store A rows")
	case <-time.After(15 * time.Second):
		t.Fatal("job did not run")
	}
}
