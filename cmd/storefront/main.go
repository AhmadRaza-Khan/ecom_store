// Command storefront renders Liquid storefronts and checkout for *.myecom.com and
// merchant custom domains.
package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ecom-platform/ecom/internal/media/mediaproc"
	"github.com/ecom-platform/ecom/internal/platform/boot"
	"github.com/ecom-platform/ecom/internal/platform/config"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/storage"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

type cfg struct {
	config.Common
	HTTPAddr string `env:"STOREFRONT_HTTP_ADDR" envDefault:":8080"`
	Storage  storage.Config
	// The image transform service (/t/...) answers on the media host
	// (cdn.ecomstatic.com in production); every other host is a storefront.
	MediaHost       string `env:"MEDIA_TRANSFORM_HOST,required"`
	MediaSigningKey string `env:"MEDIA_SIGNING_KEY,required"`
	OpsAddr         string `env:"STOREFRONT_OPS_ADDR" envDefault:"127.0.0.1:9080"`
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

	stores := tenancy.NewResolver(b.DB, b.Cache, b.Log)
	signingKey, err := base64.StdEncoding.DecodeString(c.MediaSigningKey)
	if err != nil || len(signingKey) < 32 {
		return fmt.Errorf("MEDIA_SIGNING_KEY: base64 of at least 32 bytes required")
	}
	if err := mediaproc.StartVips(); err != nil {
		return fmt.Errorf("libvips: %w", err)
	}
	images := chi.NewRouter()
	(&mediaproc.TransformHandler{TDB: b.Tenant, Store: storage.New(c.Storage), Signer: mediaproc.Signer{Key: signingKey}}).Routes(images)

	shop := chi.NewRouter()
	shop.Group(func(r chi.Router) {
		r.Use(tenancy.StorefrontMiddleware(stores))
		// Placeholder until the Liquid renderer (module 17) is mounted here.
		r.Get("/", func(w http.ResponseWriter, r *http.Request) {
			sc, _ := tenancy.FromContext(r.Context())
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprintf(w, "%s (%s): storefront renderer arrives in module 17\n", sc.Name, sc.Handle)
		})
	})

	r := httpx.NewRouter("storefront", b.Log, b.Health)
	r.Mount("/", hostSplit(c.MediaHost, images, shop))

	return httpx.Serve(ctx, b.Log, b.Health,
		httpx.ShutdownOptions{DrainDelay: c.DrainDelay, Timeout: c.ShutdownTimeout},
		httpx.NewServer(c.HTTPAddr, r, b.Log),
		httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log),
	)
}

// hostSplit routes the media host to the image service and everything else
// (store subdomains, custom domains) to the storefront.
func hostSplit(mediaHost string, images, shop http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if strings.EqualFold(host, mediaHost) {
			images.ServeHTTP(w, r)
			return
		}
		shop.ServeHTTP(w, r)
	})
}
