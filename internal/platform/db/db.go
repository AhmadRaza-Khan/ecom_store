// Package db owns Postgres connectivity. Tenant-scoped access (WithStore, RLS)
// is added by the multitenancy module on top of these pools.
package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

type Options struct {
	// StatementTimeout is applied per connection (API 5s, storefront 2s). Zero = server default.
	StatementTimeout time.Duration
	MaxConns         int32
	// RuntimeParams are extra session settings (e.g. lock_timeout for migrations).
	RuntimeParams map[string]string
	// Tracer also sees every query (tests count them).
	Tracer pgx.QueryTracer
}

// bothTracers runs the OpenTelemetry tracer and an extra one.
type bothTracers struct{ a, b pgx.QueryTracer }

func (t bothTracers) TraceQueryStart(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return t.b.TraceQueryStart(t.a.TraceQueryStart(ctx, c, d), c, d)
}

func (t bothTracers) TraceQueryEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryEndData) {
	t.a.TraceQueryEnd(ctx, c, d)
	t.b.TraceQueryEnd(ctx, c, d)
}

// Connect opens a traced pgx pool and verifies connectivity.
func Connect(ctx context.Context, url string, o Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("db: parse url: %w", err)
	}
	cfg.ConnConfig.Tracer = otelpgx.NewTracer()
	if o.Tracer != nil {
		cfg.ConnConfig.Tracer = bothTracers{cfg.ConnConfig.Tracer, o.Tracer}
	}
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnLifetimeJitter = 5 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	// pool_max_conns in the URL wins: a managed database allows few
	// connections, so each binary's share is set where it's deployed.
	if o.MaxConns > 0 && !strings.Contains(url, "pool_max_conns=") {
		cfg.MaxConns = o.MaxConns
	}
	if o.StatementTimeout > 0 {
		cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(o.StatementTimeout.Milliseconds())
	}
	for k, v := range o.RuntimeParams {
		cfg.ConnConfig.RuntimeParams[k] = v
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: open pool: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	return pool, nil
}

// PoolCollector exports pgxpool statistics as Prometheus metrics.
type PoolCollector struct {
	pool                                   *pgxpool.Pool
	acquired, idle, total, max             *prometheus.Desc
	acquireCount, acquireDuration, waitCnt *prometheus.Desc
}

func NewPoolCollector(name string, pool *pgxpool.Pool) *PoolCollector {
	l := prometheus.Labels{"pool": name}
	d := func(n, help string) *prometheus.Desc { return prometheus.NewDesc("db_pool_"+n, help, nil, l) }
	return &PoolCollector{
		pool:            pool,
		acquired:        d("acquired_conns", "Connections currently in use."),
		idle:            d("idle_conns", "Idle connections."),
		total:           d("total_conns", "Total open connections."),
		max:             d("max_conns", "Configured maximum connections."),
		acquireCount:    d("acquire_total", "Successful acquires."),
		acquireDuration: d("acquire_duration_seconds_total", "Total time spent acquiring connections."),
		waitCnt:         d("empty_acquire_total", "Acquires that had to wait for a connection."),
	}
}

func (c *PoolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.acquired, c.idle, c.total, c.max, c.acquireCount, c.acquireDuration, c.waitCnt} {
		ch <- d
	}
}

func (c *PoolCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.pool.Stat()
	ch <- prometheus.MustNewConstMetric(c.acquired, prometheus.GaugeValue, float64(s.AcquiredConns()))
	ch <- prometheus.MustNewConstMetric(c.idle, prometheus.GaugeValue, float64(s.IdleConns()))
	ch <- prometheus.MustNewConstMetric(c.total, prometheus.GaugeValue, float64(s.TotalConns()))
	ch <- prometheus.MustNewConstMetric(c.max, prometheus.GaugeValue, float64(s.MaxConns()))
	ch <- prometheus.MustNewConstMetric(c.acquireCount, prometheus.CounterValue, float64(s.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.acquireDuration, prometheus.CounterValue, s.AcquireDuration().Seconds())
	ch <- prometheus.MustNewConstMetric(c.waitCnt, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
}
