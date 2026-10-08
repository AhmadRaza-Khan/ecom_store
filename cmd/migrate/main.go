// Command migrate applies database migrations as ecom_owner. It runs as a CI deploy
// step, never on app boot.
//
//	migrate up       apply pending migrations (schema, then River), then reference data
//	migrate status   list migrations and whether they are applied
//	migrate down     roll back the latest migration (refused in production)
//	migrate lint-rls fail if any tenant table lacks the RLS pattern (specs 02 §3)
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/catalog/taxonomy"
	"github.com/ecom-platform/ecom/internal/platform/buildinfo"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db/migrate"
	"github.com/ecom-platform/ecom/internal/platform/otel"
	"github.com/ecom-platform/ecom/internal/theme/themepkg"
	"github.com/ecom-platform/ecom/themes"
)

type cfg struct {
	Env       config.Env `env:"ECOM_ENV" envDefault:"local"`
	OwnerURL  string     `env:"MIGRATE_DATABASE_URL,required"`
	LogFormat string     `env:"LOG_FORMAT" envDefault:"json"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: migrate up|status|down|lint-rls")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	log := otel.NewLogger(os.Stdout, otel.LogOptions{
		Service: "migrate", Version: buildinfo.Version, Env: string(c.Env), Text: c.LogFormat == "text",
	})

	m, err := migrate.Open(ctx, c.OwnerURL, log)
	if err != nil {
		return err
	}
	defer m.Close()

	switch args[0] {
	case "up":
		if err := m.Up(ctx); err != nil {
			return err
		}
		// Reference data shipped with the code (idempotent).
		conn, err := pgx.Connect(ctx, c.OwnerURL)
		if err != nil {
			return err
		}
		defer conn.Close(ctx)
		n, err := taxonomy.Load(ctx, conn)
		if err != nil {
			return fmt.Errorf("taxonomy: %w", err)
		}
		if n > 0 {
			log.Info("taxonomy loaded", "categories", n)
		}
		changed, err := themepkg.LoadLibrary(ctx, conn, themes.FS)
		if err != nil {
			return fmt.Errorf("theme library: %w", err)
		}
		if len(changed) > 0 {
			log.Info("theme library loaded", "themes", changed)
		}
		return nil
	case "down":
		if c.Env == config.EnvProduction || c.Env == config.EnvStaging {
			return errors.New("down is disabled outside local/test: migrations are forward-only (expand/contract)")
		}
		return m.Down(ctx)
	case "status":
		lines, err := m.Status(ctx)
		if err != nil {
			return err
		}
		for _, l := range lines {
			state := "pending"
			if l.Applied {
				state = "applied"
			}
			fmt.Printf("%-8s %s\n", state, l.File)
		}
		return nil
	case "lint-rls":
		violations, err := m.LintRLS(ctx)
		if err != nil {
			return err
		}
		for _, v := range violations {
			fmt.Println("RLS violation:", v)
		}
		if len(violations) > 0 {
			return fmt.Errorf("%d RLS violation(s)", len(violations))
		}
		fmt.Println("rls lint: ok")
		return nil
	default:
		return fmt.Errorf("unknown command %q (want up|status|down|lint-rls)", args[0])
	}
}
