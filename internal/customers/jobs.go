package customers

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

// materializeAt: segments this large get a nightly member snapshot that
// campaigns and discounts read instead of re-running the query.
const materializeAt = 10_000

// SegmentsNightlyArgs refreshes segment counts and snapshots large segments.
type SegmentsNightlyArgs struct{}

func (SegmentsNightlyArgs) Kind() string { return "customers.segments_nightly" }

type SegmentsNightlyWorker struct {
	river.WorkerDefaults[SegmentsNightlyArgs]
	Customers *Service
	Stores    *tenancy.Resolver
}

func (w *SegmentsNightlyWorker) Timeout(*river.Job[SegmentsNightlyArgs]) time.Duration {
	return 2 * time.Hour
}

func (w *SegmentsNightlyWorker) Work(ctx context.Context, _ *river.Job[SegmentsNightlyArgs]) error {
	s := w.Customers
	due, err := customersdb.New(s.pool).SegmentsToMaterialize(ctx, materializeAt)
	if err != nil {
		return err
	}
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "segments"})
	for _, d := range due {
		sc, err := w.Stores.ByID(ctx, d.StoreID)
		if err != nil {
			continue // closed store
		}
		sctx := tenancy.NewContext(ctx, sc)
		err = s.tdb.WithStore(sctx, d.StoreID, func(tx db.TenantTx) error {
			q := customersdb.New(tx)
			g, err := q.GetSegment(sctx, d.ID)
			if err != nil {
				return err
			}
			n, err := s.refreshCount(sctx, tx, q, g)
			if err != nil {
				return err
			}
			if n >= materializeAt {
				return s.materialize(sctx, tx, g)
			}
			if g.MaterializedAt != nil { // shrank below the threshold
				if err := q.ClearSegmentMembers(sctx, g.ID); err != nil {
					return err
				}
				_, err = tx.Exec(sctx, "UPDATE segments SET materialized_at = NULL WHERE id = $1", g.ID)
				return err
			}
			return nil
		})
		if err != nil {
			s.log.WarnContext(ctx, "segment refresh", "store_id", d.StoreID, "segment_id", d.ID, "error", err)
		}
	}
	return nil
}

func SegmentsNightlyJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return SegmentsNightlyArgs{}, nil }, nil)
}

// CleanupArgs deletes expired sign-in codes and old sessions.
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "customers.cleanup" }

type CleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	Customers *Service
}

func (w *CleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	q := customersdb.New(w.Customers.pool)
	if _, err := q.DeleteExpiredOTPs(ctx); err != nil {
		return err
	}
	_, err := q.DeleteExpiredSessions(ctx)
	return err
}

func CleanupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil }, nil)
}
