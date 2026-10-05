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
	"github.com/ecom-platform/ecom/internal/media"
	"github.com/ecom-platform/ecom/internal/media/mediaproc"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/boot"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/mailer"
	"github.com/ecom-platform/ecom/internal/platform/netsafe"
	"github.com/ecom-platform/ecom/internal/platform/storage"
)

type cfg struct {
	config.Common
	Mail    mailer.Config
	Storage storage.Config
	// MEDIA_WORKERS bounds concurrent image/video jobs (CPU and memory heavy).
	MediaWorkers int `env:"MEDIA_WORKERS" envDefault:"2"`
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
	mail, provider, err := mailer.New(c.Mail)
	if err != nil {
		return err
	}
	b.Log.Info("email provider", "provider", provider)

	workers := river.NewWorkers()
	river.AddWorker(workers, &jobs.HeartbeatWorker{})
	river.AddWorker(workers, &identity.SendEmailWorker{Mailer: mail})
	river.AddWorker(workers, &identity.LoginAttemptPartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &oauth.CleanupWorker{Pool: b.Platform.Pool()})
	river.AddWorker(workers, &audit.PartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	if err := mediaproc.StartVips(); err != nil {
		return fmt.Errorf("libvips: %w", err)
	}
	store := storage.New(c.Storage)
	b.Health.Add("storage", store.Ping)
	processor := &mediaproc.Processor{TDB: b.Tenant, Store: store, RC: b.Cache, Fetcher: netsafe.New(netsafe.Options{}), Log: b.Log}
	processor.Register(workers)
	river.AddWorker(workers, &mediaproc.CleanupWorker{Pool: b.Platform.Pool(), Store: store, Log: b.Log})
	// Module workers are registered here as they are built.

	client, err := jobs.NewWorkerClient(b.DB, b.Log, jobs.WorkerOptions{
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			jobs.HeartbeatPeriodicJob(),
			identity.LoginAttemptPartitionsJob(),
			oauth.CleanupJob(),
			audit.PartitionsJob(),
			mediaproc.CleanupJob(),
		},
		MaxWorkers: c.MaxWorkers,
		Queues:     map[string]int{media.QueueMedia: c.MediaWorkers},
	})
	if err != nil {
		return err
	}
	processor.Jobs = client // follow-up jobs (AVIF) are enqueued by the same client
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
