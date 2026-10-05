// Command worker runs River jobs: emails, webhooks, image processing, search
// indexing, exports, courier sync and scheduled jobs.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/boot"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/mailer"
)

type cfg struct {
	config.Common
	Mail mailer.SMTPConfig
	// The worker has no public listener; health, metrics and pprof are internal.
	OpsAddr    string `env:"WORKER_OPS_ADDR" envDefault:"127.0.0.1:9082"`
	MaxWorkers int    `env:"WORKER_MAX_WORKERS" envDefault:"50"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	b, err := boot.Start(ctx, "worker", c.Common, db.Options{})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	if b.Platform == nil {
		return errors.New("worker: DATABASE_PLATFORM_URL is required (global maintenance jobs)")
	}
	smtp, err := mailer.NewSMTP(c.Mail)
	if err != nil {
		return err
	}

	workers := river.NewWorkers()
	river.AddWorker(workers, &jobs.HeartbeatWorker{})
	river.AddWorker(workers, &identity.SendEmailWorker{Mailer: smtp})
	river.AddWorker(workers, &identity.LoginAttemptPartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &oauth.CleanupWorker{Pool: b.Platform.Pool()})
	river.AddWorker(workers, &audit.PartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	// Module workers are registered here as they are built.

	client, err := jobs.NewWorkerClient(b.DB, b.Log, jobs.WorkerOptions{
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			jobs.HeartbeatPeriodicJob(),
			identity.LoginAttemptPartitionsJob(),
			oauth.CleanupJob(),
			audit.PartitionsJob(),
		},
		MaxWorkers: c.MaxWorkers,
	})
	if err != nil {
		return err
	}
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("worker: start river: %w", err)
	}

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return httpx.Serve(gctx, b.Log, b.Health,
			httpx.ShutdownOptions{Timeout: c.ShutdownTimeout},
			httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log))
	})
	g.Go(func() error {
		<-gctx.Done()
		// Soft stop: finish in-flight jobs; hard-cancel them if they exceed the timeout.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.ShutdownTimeout)
		defer cancel()
		b.Log.Info("shutdown: stopping river")
		if err := client.Stop(sctx); err != nil {
			b.Log.Warn("shutdown: soft stop timed out, cancelling jobs", slog.Any("error", err))
			hctx, hcancel := context.WithTimeout(context.WithoutCancel(ctx), c.ShutdownTimeout)
			defer hcancel()
			return client.StopAndCancel(hctx)
		}
		return nil
	})
	return g.Wait()
}
