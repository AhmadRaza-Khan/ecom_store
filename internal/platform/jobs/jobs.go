// Package jobs configures River, the Postgres-backed job queue. Inserting a job in
// the same transaction as a write (InsertTx) is the outbox: no lost events.
package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

const QueueDefault = river.QueueDefault

type Client = river.Client[pgx.Tx]

// NewInsertClient returns a client that can only enqueue (api, storefront).
func NewInsertClient(pool *pgxpool.Pool, log *slog.Logger) (*Client, error) {
	c, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Logger: log})
	if err != nil {
		return nil, fmt.Errorf("jobs: insert client: %w", err)
	}
	return c, nil
}

type WorkerOptions struct {
	Workers      *river.Workers
	PeriodicJobs []*river.PeriodicJob
	MaxWorkers   int
	// Queues adds queues beside "default" (name -> max concurrent jobs), e.g.
	// a small CPU-bound "media" queue so image work can't starve emails.
	Queues map[string]int
}

// NewWorkerClient returns a client that works jobs (cmd/worker).
func NewWorkerClient(pool *pgxpool.Pool, log *slog.Logger, o WorkerOptions) (*Client, error) {
	if o.MaxWorkers == 0 {
		o.MaxWorkers = 50
	}
	queues := map[string]river.QueueConfig{QueueDefault: {MaxWorkers: o.MaxWorkers}}
	for name, n := range o.Queues {
		queues[name] = river.QueueConfig{MaxWorkers: n}
	}
	c, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Logger:       log,
		Workers:      o.Workers,
		PeriodicJobs: o.PeriodicJobs,
		Queues:       queues,
		JobTimeout:   5 * time.Minute,
		// A job whose worker died (OOM, deploy) is retried after this; it must
		// exceed the longest job timeout (provisioning: 5 min).
		RescueStuckJobsAfter: 15 * time.Minute,
	})
	if err != nil {
		return nil, fmt.Errorf("jobs: worker client: %w", err)
	}
	return c, nil
}

// HeartbeatArgs is a periodic no-op job. Its last-run timestamp proves the worker
// is pulling jobs end to end (DB -> River -> worker); alert if it goes stale.
type HeartbeatArgs struct{}

func (HeartbeatArgs) Kind() string { return "platform.heartbeat" }

var heartbeatTimestamp = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "worker_heartbeat_timestamp_seconds",
	Help: "Unix time the heartbeat job last ran.",
})

type HeartbeatWorker struct {
	river.WorkerDefaults[HeartbeatArgs]
}

func (HeartbeatWorker) Work(context.Context, *river.Job[HeartbeatArgs]) error {
	heartbeatTimestamp.SetToCurrentTime()
	return nil
}

func HeartbeatPeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(
		river.PeriodicInterval(time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return HeartbeatArgs{}, nil },
		&river.PeriodicJobOpts{RunOnStart: true},
	)
}
