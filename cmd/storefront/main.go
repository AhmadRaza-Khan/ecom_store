// Command storefront renders Liquid storefronts and checkout for *.myecom.com and
// merchant custom domains.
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
	HTTPAddr string `env:"STOREFRONT_HTTP_ADDR" envDefault:":8080"`
	OpsAddr  string `env:"STOREFRONT_OPS_ADDR" envDefault:"127.0.0.1:9080"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "storefront:", err)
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
	b, err := boot.Start(ctx, "storefront", c.Common, db.Options{StatementTimeout: 2 * time.Second})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	r := httpx.NewRouter("storefront", b.Log, b.Health)
	// Host-based store resolution and the Liquid renderer are mounted here (modules 02, 17).

	return httpx.Serve(ctx, b.Log, b.Health,
		httpx.ShutdownOptions{DrainDelay: c.DrainDelay, Timeout: c.ShutdownTimeout},
		httpx.NewServer(c.HTTPAddr, r, b.Log),
		httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log),
	)
}
