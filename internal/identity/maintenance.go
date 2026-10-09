package identity

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// LoginAttemptPartitionsArgs keeps monthly login_attempts partitions ahead of
// time and drops those past the 90-day retention (specs 01 §5).
type LoginAttemptPartitionsArgs struct{}

func (LoginAttemptPartitionsArgs) Kind() string { return "identity.login_attempt_partitions" }

type LoginAttemptPartitionsWorker struct {
	river.WorkerDefaults[LoginAttemptPartitionsArgs]
	Pool *pgxpool.Pool // sooquna_platform
	Log  *slog.Logger
}

const loginAttemptRetentionDays = 90

func (w *LoginAttemptPartitionsWorker) Work(ctx context.Context, _ *river.Job[LoginAttemptPartitionsArgs]) error {
	if _, err := w.Pool.Exec(ctx, `SELECT ensure_login_attempt_partitions(now()::date, 3)`); err != nil {
		return err
	}
	rows, err := w.Pool.Query(ctx, `SELECT drop_old_login_attempt_partitions($1)`, loginAttemptRetentionDays)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		w.Log.InfoContext(ctx, "dropped login_attempts partition", slog.String("partition", name))
	}
	return rows.Err()
}

func LoginAttemptPartitionsJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return LoginAttemptPartitionsArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true})
}
