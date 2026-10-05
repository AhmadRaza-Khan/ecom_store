package jobs

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

// Store is embedded in every tenant job's args:
//
//	type ReindexArgs struct {
//		jobs.Store
//		ProductID uuid.UUID `json:"product_id"`
//	}
//
// Embedding it is what satisfies StoreJobArgs, so a tenant job without a store
// id does not compile when inserted with InsertForStore or worked with
// AddStoreWorker.
type Store struct {
	ID uuid.UUID `json:"store_id"`
}

func (s Store) StoreID() uuid.UUID { return s.ID }

// StoreJobArgs is implemented by job args that embed Store.
type StoreJobArgs interface {
	river.JobArgs
	StoreID() uuid.UUID
}

// InsertForStore enqueues a tenant job in the same transaction as the write that
// caused it (the outbox). The args must belong to the transaction's store.
func InsertForStore[T StoreJobArgs](ctx context.Context, c *Client, tx db.TenantTx, args T, opts *river.InsertOpts) (*rivertype.JobInsertResult, error) {
	if args.StoreID() != tx.StoreID() {
		return nil, fmt.Errorf("jobs: %s args store %s does not match transaction store %s",
			args.Kind(), args.StoreID(), tx.StoreID())
	}
	return c.InsertTx(ctx, tx.PgxTx(), args, opts)
}

// StoreWorkFunc does a tenant job's work inside its store's RLS context.
type StoreWorkFunc[T StoreJobArgs] func(ctx context.Context, tx db.TenantTx, job *river.Job[T]) error

type storeWorker[T StoreJobArgs] struct {
	river.WorkerDefaults[T]
	tdb  *db.TenantDB
	work StoreWorkFunc[T]
}

func (w *storeWorker[T]) Work(ctx context.Context, job *river.Job[T]) error {
	storeID := job.Args.StoreID()
	ctx = otel.WithLogAttrs(ctx, slog.String("store_id", storeID.String()), slog.Int64("job_id", job.ID))
	return w.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return w.work(ctx, tx, job)
	})
}

// AddStoreWorker registers a tenant worker; every execution runs in WithStore for
// the job's store, with store_id on its logs.
func AddStoreWorker[T StoreJobArgs](workers *river.Workers, tdb *db.TenantDB, work StoreWorkFunc[T]) {
	river.AddWorker[T](workers, &storeWorker[T]{tdb: tdb, work: work})
}
