// Package retention removes personal data past its retention period (specs
// 34 §5). Tables with their own job aren't repeated here: login attempts
// (identity), audit events (audit), analytics events (analytics), API and
// webhook logs (apps), OAuth codes and tokens (oauth), carts (checkout),
// closed stores (ops). docs/security/retention.md lists every table.
package retention

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

// A Rule deletes a table's rows once Column is older than Keep, or, with
// Anonymize, clears their personal fields and keeps the row.
type Rule struct {
	Table, Column string
	Keep          time.Duration
	// Anonymize is a SET list; the row stays (its counts feed reports).
	Anonymize string
}

const day = 24 * time.Hour

// Schedule is the retention of the tables without a job of their own.
var Schedule = []Rule{
	// Transactional emails and WhatsApp messages: recipients and delivery status.
	{Table: "messages", Column: "created_at", Keep: 395 * day},
	// Marketing emails: campaign reports count these rows, so they stay without
	// the address (the token still unsubscribes: it resolves to the customer).
	{Table: "marketing_messages", Column: "created_at", Keep: 395 * day, Anonymize: `email = 'redacted@invalid', vars = '{}'`},
	// Visitor sessions, kept as long as the analytics events they summarise.
	{Table: "analytics_sessions", Column: "last_seen_at", Keep: 395 * day},
	// Ad platform conversion deliveries (deduplication only).
	{Table: "conversion_events", Column: "created_at", Keep: 90 * day},
	// The admin's notification bell (reads cascade).
	{Table: "admin_notifications", Column: "created_at", Keep: 180 * day},
}

// batch keeps each statement short: no long locks on busy tables.
const batch = 5000

type Args struct{}

func (Args) Kind() string { return "retention.purge" }

type Worker struct {
	river.WorkerDefaults[Args]
	Pool *pgxpool.Pool // sooquna_platform: every store
	Log  *slog.Logger
}

func (w *Worker) Timeout(*river.Job[Args]) time.Duration { return time.Hour }

func (w *Worker) Work(ctx context.Context, _ *river.Job[Args]) error {
	for _, r := range Schedule {
		n, err := Apply(ctx, w.Pool, r)
		if err != nil {
			return fmt.Errorf("retention %s: %w", r.Table, err)
		}
		if n > 0 {
			w.Log.InfoContext(ctx, "retention", slog.String("table", r.Table), slog.Bool("anonymized", r.Anonymize != ""), slog.Int64("rows", n))
		}
	}
	return nil
}

// Apply runs one rule to completion, in batches.
func Apply(ctx context.Context, pool *pgxpool.Pool, r Rule) (int64, error) {
	table, col := pgx.Identifier{r.Table}.Sanitize(), pgx.Identifier{r.Column}.Sanitize()
	pick := `SELECT ctid FROM ` + table + ` WHERE ` + col + ` < now() - make_interval(secs => $1)`
	q := `DELETE FROM ` + table + ` WHERE ctid IN (` + pick + ` LIMIT $2)`
	if r.Anonymize != "" {
		// The marker keeps an anonymized row from being picked again.
		q = `UPDATE ` + table + ` SET ` + r.Anonymize + ` WHERE ctid IN (` + pick + ` AND email <> 'redacted@invalid' LIMIT $2)`
	}
	var total int64
	for {
		tag, err := pool.Exec(ctx, q, r.Keep.Seconds(), batch) // nosemgrep: sql-string-concat -- identifiers from Schedule, sanitized
		if err != nil {
			return total, err
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < batch || ctx.Err() != nil {
			return total, ctx.Err()
		}
	}
}

func Job() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return Args{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
