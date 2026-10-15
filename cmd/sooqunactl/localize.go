package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/db"
)

type localizeCfg struct {
	DatabaseURL         string `env:"DATABASE_URL,required"`
	PlatformDatabaseURL string `env:"DATABASE_PLATFORM_URL,required"`
}

// runLocalize: `localize seed <store-handle|all>` adds the default
// translations (policies, menus, theme sample text) for every language a
// store has besides its primary one (specs 28). Existing translations stay.
func runLocalize(ctx context.Context, args []string) error {
	if len(args) != 3 || args[1] != "seed" {
		return errors.New("usage: sooqunactl localize seed <store-handle|all>")
	}
	c, err := config.Load[localizeCfg]()
	if err != nil {
		return err
	}
	app, err := db.Connect(ctx, c.DatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer app.Close()
	plat, err := db.Connect(ctx, c.PlatformDatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer plat.Close()
	tdb := db.NewTenantDB(app)
	svc := localize.NewService(tdb, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.RegisterSeeder(content.SeedTranslations)
	q, arg := `SELECT id, handle, name, primary_locale FROM stores WHERE status NOT IN ('closed', 'provisioning') ORDER BY created_at`, []any{}
	if args[2] != "all" {
		q, arg = `SELECT id, handle, name, primary_locale FROM stores WHERE handle = $1`, []any{args[2]}
	}
	rows, err := plat.Query(ctx, q, arg...)
	if err != nil {
		return err
	}
	type st struct {
		id                    uuid.UUID
		handle, name, primary string
	}
	stores, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (st, error) {
		var x st
		return x, r.Scan(&x.id, &x.handle, &x.name, &x.primary)
	})
	if err != nil {
		return err
	}
	if len(stores) == 0 {
		return fmt.Errorf("no store %q", args[2])
	}
	for _, s := range stores {
		var n int
		err := tdb.WithStore(ctx, s.id, func(tx db.TenantTx) error {
			var before int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM translations`).Scan(&before); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT locale FROM store_locales WHERE locale <> $1`, s.primary)
			if err != nil {
				return err
			}
			locales, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, l := range locales {
				if err := svc.SeedDefaults(ctx, tx, l, s.name); err != nil {
					return err
				}
			}
			var after int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM translations`).Scan(&after); err != nil {
				return err
			}
			n = after - before
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", s.handle, err)
		}
		fmt.Printf("%s: %d default translations added\n", s.handle, n)
	}
	return nil
}
