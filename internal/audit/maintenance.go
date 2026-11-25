package audit

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// Retention ceilings. Store events are kept for the longest plan tier (3 years);
// shorter per-plan retention (90 days Basic, 1 year Grow) is applied by the
// billing module (29) once plans exist.
const (
	storeRetentionDays    = 3 * 365
	platformRetentionDays = 2 * 365
)

// PartitionsArgs creates upcoming monthly audit partitions and drops expired ones.
type PartitionsArgs struct{}

func (PartitionsArgs) Kind() string { return "audit.partitions" }

type PartitionsWorker struct {
	river.WorkerDefaults[PartitionsArgs]
	Pool *pgxpool.Pool // sooquna_platform
	Log  *slog.Logger
}

func (w *PartitionsWorker) Work(ctx context.Context, _ *river.Job[PartitionsArgs]) error {
	// Kept for good (no retention here): only next months are created.
	// inventory_adjustments had its months made only by its migration.
	for _, table := range []string{"inventory_adjustments", "conversation_messages"} {
		if _, err := w.Pool.Exec(ctx, `SELECT ensure_monthly_partitions($1, now()::date, 3)`, table); err != nil {
			return err
		}
	}
	for table, keep := range map[string]int{"audit_events": storeRetentionDays, "platform_audit_events": platformRetentionDays} {
		if _, err := w.Pool.Exec(ctx, `SELECT ensure_monthly_partitions($1, now()::date, 3)`, table); err != nil {
			return err
		}
		rows, err := w.Pool.Query(ctx, `SELECT drop_monthly_partitions($1, $2)`, table, keep)
		if err != nil {
			return err
		}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			w.Log.InfoContext(ctx, "dropped audit partition", slog.String("partition", name))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

func PartitionsJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return PartitionsArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}
