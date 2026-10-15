package theme

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// SnapshotArgs: the daily automatic restore point of every live theme that
// changed since its last one (specs 19 §2). The newest 30 are kept.
type SnapshotArgs struct{}

func (SnapshotArgs) Kind() string { return "theme.daily_snapshot" }

func SnapshotJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return SnapshotArgs{}, nil }, &river.PeriodicJobOpts{})
}

type SnapshotWorker struct {
	river.WorkerDefaults[SnapshotArgs]
	Themes *Service
	Pool   *pgxpool.Pool // sooquna_platform: lists stores
}

func (w *SnapshotWorker) Timeout(*river.Job[SnapshotArgs]) time.Duration { return time.Hour }

func (w *SnapshotWorker) Work(ctx context.Context, _ *river.Job[SnapshotArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT id FROM stores WHERE status NOT IN ('closed', 'provisioning')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	taken := 0
	for _, sid := range stores {
		if err := w.Themes.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
			ok, err := w.Themes.DailySnapshot(ctx, tx)
			if ok {
				taken++
			}
			return err
		}); err != nil {
			w.Themes.log.WarnContext(ctx, "theme daily snapshot", "store_id", sid, "error", err)
		}
	}
	w.Themes.log.InfoContext(ctx, "theme daily snapshots", "stores", len(stores), "taken", taken)
	return nil
}
