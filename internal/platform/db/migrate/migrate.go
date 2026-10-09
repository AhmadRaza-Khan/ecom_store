// Package migrate applies goose schema migrations and River's queue tables.
// It runs as sooquna_owner from CI (cmd/migrate), never on app boot.
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"

	sooqunadb "github.com/sooquna/sooquna/db"
)

// lockTimeout keeps migrations from queueing behind long-held locks and
// blocking production traffic (specs 35 §3).
const lockTimeout = "3s"

type Migrator struct {
	sqlDB *sql.DB
	pool  *pgxpool.Pool
	goose *goose.Provider
	log   *slog.Logger
}

// Open connects with ownerURL (the sooquna_owner role).
func Open(ctx context.Context, ownerURL string, log *slog.Logger) (*Migrator, error) {
	connCfg, err := pgx.ParseConfig(ownerURL)
	if err != nil {
		return nil, fmt.Errorf("migrate: parse url: %w", err)
	}
	connCfg.RuntimeParams["lock_timeout"] = lockTimeout
	sqlDB := stdlib.OpenDB(*connCfg)

	poolCfg, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("migrate: parse url: %w", err)
	}
	poolCfg.ConnConfig.RuntimeParams["lock_timeout"] = lockTimeout
	poolCfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("migrate: open pool: %w", err)
	}

	fsys, err := fs.Sub(sooqunadb.Migrations, "migrations")
	if err != nil {
		return nil, err
	}
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, goose.WithSessionLocker(locker))
	if err != nil {
		_ = sqlDB.Close()
		pool.Close()
		return nil, fmt.Errorf("migrate: goose: %w", err)
	}
	return &Migrator{sqlDB: sqlDB, pool: pool, goose: p, log: log}, nil
}

func (m *Migrator) Close() error {
	m.pool.Close()
	return m.sqlDB.Close()
}

// Up applies pending schema migrations, then River's queue tables. Schema goes
// first so River's tables inherit the default privileges granted to app roles.
func (m *Migrator) Up(ctx context.Context) error {
	res, err := m.goose.Up(ctx)
	for _, r := range res {
		m.log.Info("migration applied", slog.String("file", r.Source.Path), slog.Duration("took", r.Duration))
	}
	if err != nil {
		return fmt.Errorf("migrate: up: %w", err)
	}

	rm, err := rivermigrate.New(riverpgxv5.New(m.pool), &rivermigrate.Config{Logger: m.log})
	if err != nil {
		return fmt.Errorf("migrate: river: %w", err)
	}
	rres, err := rm.Migrate(ctx, rivermigrate.DirectionUp, nil)
	if err != nil {
		return fmt.Errorf("migrate: river up: %w", err)
	}
	for _, v := range rres.Versions {
		m.log.Info("river migration applied", slog.Int("river_migration", v.Version))
	}
	return nil
}

// Down rolls back the most recent schema migration. Local/test only: production
// is forward-only (expand/contract).
func (m *Migrator) Down(ctx context.Context) error {
	r, err := m.goose.Down(ctx)
	if errors.Is(err, goose.ErrNoNextVersion) {
		m.log.Info("nothing to roll back")
		return nil
	}
	if err != nil {
		return fmt.Errorf("migrate: down: %w", err)
	}
	m.log.Info("migration rolled back", slog.String("file", r.Source.Path))
	return nil
}

type StatusLine struct {
	Version int64
	File    string
	Applied bool
}

func (m *Migrator) Status(ctx context.Context) ([]StatusLine, error) {
	st, err := m.goose.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("migrate: status: %w", err)
	}
	out := make([]StatusLine, len(st))
	for i, s := range st {
		out[i] = StatusLine{Version: s.Source.Version, File: s.Source.Path, Applied: s.State == goose.StateApplied}
	}
	return out, nil
}

// LintRLS runs CheckRLS against the migrated database.
func (m *Migrator) LintRLS(ctx context.Context) ([]RLSViolation, error) {
	return CheckRLS(ctx, m.pool)
}
