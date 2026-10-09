package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/search"
)

type searchCfg struct {
	DatabaseURL         string `env:"DATABASE_URL,required"`
	PlatformDatabaseURL string `env:"DATABASE_PLATFORM_URL,required"`
	MeiliURL            string `env:"MEILI_URL,required"`
	MeiliKey            string `env:"MEILI_MASTER_KEY"`
	IndexPrefix         string `env:"SEARCH_INDEX_PREFIX"`
}

// runSearch: `search setup` creates the indexes and applies settings;
// `search reindex <store-handle|all>` rebuilds documents now (specs 25 §5).
func runSearch(ctx context.Context, args []string) error {
	c, err := config.Load[searchCfg]()
	if err != nil {
		return err
	}
	app, err := db.Connect(ctx, c.DatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer app.Close()
	svc := search.NewService(search.Config{MeiliURL: c.MeiliURL, MeiliKey: c.MeiliKey, IndexPrefix: c.IndexPrefix}, db.NewTenantDB(app), nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Indexer().Setup(ctx); err != nil {
		return err
	}
	if args[1] == "setup" {
		fmt.Println("search indexes are ready")
		return nil
	}
	if len(args) != 3 {
		return errors.New("usage: sooqunactl search reindex <store-handle|all>")
	}
	plat, err := db.Connect(ctx, c.PlatformDatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer plat.Close()
	q, arg := `SELECT id, handle FROM stores WHERE status NOT IN ('closed', 'provisioning') ORDER BY created_at`, []any{}
	if args[2] != "all" {
		q, arg = `SELECT id, handle FROM stores WHERE handle = $1`, []any{args[2]}
	}
	rows, err := plat.Query(ctx, q, arg...)
	if err != nil {
		return err
	}
	type st struct {
		ID     uuid.UUID
		Handle string
	}
	stores, err := pgx.CollectRows(rows, pgx.RowToStructByPos[st])
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		return fmt.Errorf("no store %q", args[2])
	}
	for _, s := range stores {
		n, err := svc.Indexer().ReindexStore(ctx, s.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Handle, err)
		}
		fmt.Printf("%s: %d documents\n", s.Handle, n)
	}
	return nil
}
