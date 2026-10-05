// Command api serves the Admin API, Storefront API and OAuth endpoints
// (api.ecom.com, accounts.ecom.com).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ecom-platform/ecom/internal/platform/boot"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

type cfg struct {
	config.Common
	HTTPAddr string `env:"API_HTTP_ADDR" envDefault:":8081"`
	OpsAddr  string `env:"API_OPS_ADDR" envDefault:"127.0.0.1:9081"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "api:", err)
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
	b, err := boot.Start(ctx, "api", c.Common, db.Options{StatementTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	r := httpx.NewRouter("api", b.Log, b.Health)
	// Module routes (auth, admin/v1, ...) are mounted here as they are built.

	return httpx.Serve(ctx, b.Log, b.Health,
		httpx.ShutdownOptions{DrainDelay: c.DrainDelay, Timeout: c.ShutdownTimeout},
		httpx.NewServer(c.HTTPAddr, r, b.Log),
		httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log),
	)
}
