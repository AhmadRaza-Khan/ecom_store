// Package boot performs the startup sequence shared by api, storefront and worker:
// logger, tracing, error reporting, Postgres, Valkey and health checks.
package boot

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/platform/buildinfo"
	"github.com/ecom-platform/ecom/internal/platform/cache"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

type Base struct {
	Service  string
	Config   config.Common
	Log      *slog.Logger
	DB       *pgxpool.Pool  // ecom_app role, RLS enforced
	Tenant   *db.TenantDB   // the only way to query tenant tables
	Platform *db.PlatformDB // ecom_platform role; nil unless DATABASE_PLATFORM_URL is set
	Cache    *redis.Client
	Health   *httpx.Health

	closers []func(context.Context) error
}

// Start initialises shared dependencies. On error, anything already opened is
// closed; on success the caller must Close on shutdown.
func Start(ctx context.Context, service string, cfg config.Common, dbOpts db.Options) (*Base, error) {
	b, err := start(ctx, service, cfg, dbOpts)
	if err != nil {
		_ = b.Close(ctx)
		return nil, err
	}
	return b, nil
}

func start(ctx context.Context, service string, cfg config.Common, dbOpts db.Options) (*Base, error) {
	level, _ := cfg.SlogLevel()
	log := otel.NewLogger(os.Stdout, otel.LogOptions{
		Service: service, Version: buildinfo.Version, Env: string(cfg.Env),
		Level: level, Text: cfg.LogFormat == "text",
	})
	slog.SetDefault(log)
	b := &Base{Service: service, Config: cfg, Log: log, Health: httpx.NewHealth()}

	shutdownTracing, err := otel.SetupTracing(ctx, otel.TraceOptions{
		Service: service, Version: buildinfo.Version, Env: string(cfg.Env),
		Endpoint: cfg.OTLPEndpoint, SampleRatio: cfg.TraceSampleRatio,
	})
	if err != nil {
		return b, err
	}
	b.closers = append(b.closers, shutdownTracing)

	flushSentry, err := otel.SetupSentry(otel.SentryOptions{DSN: cfg.SentryDSN, Release: buildinfo.Version, Env: string(cfg.Env)})
	if err != nil {
		return b, err
	}
	b.closers = append(b.closers, func(context.Context) error { flushSentry(); return nil })

	pool, err := db.Connect(ctx, cfg.DatabaseURL, dbOpts)
	if err != nil {
		return b, err
	}
	b.DB = pool
	b.Tenant = db.NewTenantDB(pool)
	b.closers = append(b.closers, func(context.Context) error { pool.Close(); return nil })
	prometheus.MustRegister(db.NewPoolCollector("app", pool))
	b.Health.Add("postgres", pool.Ping)

	if cfg.PlatformDatabaseURL != "" {
		ppool, err := db.Connect(ctx, cfg.PlatformDatabaseURL, db.Options{
			StatementTimeout: dbOpts.StatementTimeout, MaxConns: 10,
		})
		if err != nil {
			return b, err
		}
		b.Platform = db.NewPlatformDB(ppool)
		b.closers = append(b.closers, func(context.Context) error { ppool.Close(); return nil })
		prometheus.MustRegister(db.NewPoolCollector("platform", ppool))
		b.Health.Add("postgres_platform", ppool.Ping)
	}

	rc, err := cache.Connect(ctx, cfg.ValkeyURL)
	if err != nil {
		return b, err
	}
	b.Cache = rc
	b.closers = append(b.closers, func(context.Context) error { return rc.Close() })
	b.Health.Add("valkey", func(ctx context.Context) error { return rc.Ping(ctx).Err() })

	log.Info("started", slog.String("commit", buildinfo.Commit))
	return b, nil
}

// Close releases resources in reverse order of acquisition.
func (b *Base) Close(ctx context.Context) error {
	var errs []error
	for i := len(b.closers) - 1; i >= 0; i-- {
		errs = append(errs, b.closers[i](ctx))
	}
	return errors.Join(errs...)
}
