// Command storefront renders Liquid storefronts and checkout for *.sooquna.store and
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
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/domains"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/media/mediaproc"
	"github.com/sooquna/sooquna/internal/platform/boot"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/storefrontapi"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type cfg struct {
	config.Common
	HTTPAddr string `env:"STOREFRONT_HTTP_ADDR" envDefault:":8080"`
	Storage  storage.Config
	// The image transform service (/t/...) answers on the media host
	// (cdn.sooquna-cdn.com in production); every other host is a storefront.
	MediaHost       string `env:"MEDIA_TRANSFORM_HOST,required"`
	MediaSigningKey string `env:"MEDIA_SIGNING_KEY,required"`
	OpsAddr         string `env:"STOREFRONT_OPS_ADDR" envDefault:"127.0.0.1:9080"`
	// Customer accounts (module 10): links in buyer emails, password hashing,
	// rate limits by client IP.
	StorefrontDomain string               `env:"STOREFRONT_DOMAIN,required"`
	StorefrontPort   string               `env:"STOREFRONT_PUBLIC_PORT"`
	ClientIPSource   httpx.ClientIPSource `env:"CLIENT_IP_SOURCE" envDefault:"remote_addr"`
	Argon2           identity.Argon2Params
	// ENCRYPTION_KEYS decrypt merchants' payment credentials (SkipCash).
	EncryptionKeys string `env:"ENCRYPTION_KEYS,required"`
	APIURL         string `env:"API_URL"`
	// ADMIN_URL may frame the storefront (theme editor).
	AdminURL string `env:"ADMIN_URL"`
	// Search (specs 25); without MEILI_URL search uses the database.
	MeiliURL          string `env:"MEILI_URL"`
	SearchEmbedder    string `env:"SEARCH_EMBEDDER"`
	MeiliKey          string `env:"MEILI_MASTER_KEY"`
	SearchIndexPrefix string `env:"SEARCH_INDEX_PREFIX"`
	// Invoice PDFs customers download (specs 15).
	GotenbergURL string `env:"GOTENBERG_URL"`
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

	jobClient, err := jobs.NewInsertClient(b.DB, b.Log) // buyer emails go through the outbox
	if err != nil {
		return err
	}
	// The same services as the API (cart and checkout price with catalog,
	// discounts, taxes and shipping); the storefront only mounts buyer routes.
	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return fmt.Errorf("ENCRYPTION_KEYS: %w", err)
	}
	var platformPool *pgxpool.Pool
	if b.Platform != nil {
		platformPool = b.Platform.Pool()
	}
	svc := app.Build(app.Config{StorefrontDomain: c.StorefrontDomain, StorefrontPort: c.StorefrontPort, APIURL: c.APIURL,
		MeiliURL: c.MeiliURL, MeiliKey: c.MeiliKey, SearchIndexPrefix: c.SearchIndexPrefix, SearchEmbedder: c.SearchEmbedder, GotenbergURL: c.GotenbergURL}, app.Deps{
		Platform: platformPool, Tenant: b.Tenant, Cache: b.Cache, Jobs: jobClient, Resolver: stores, Storage: storage.New(c.Storage),
		Argon2: c.Argon2, IPSource: c.ClientIPSource, Keyring: keyring, Log: b.Log})

	mediaBase := "https://" + c.MediaHost
	if c.StorefrontPort != "" && c.StorefrontPort != "443" {
		mediaBase += ":" + c.StorefrontPort
	}
	renderer := render.New(render.Config{MediaBaseURL: mediaBase, Signer: mediaproc.Signer{Key: signingKey}, Argon2: c.Argon2, IPSource: c.ClientIPSource,
		AdminURL: c.AdminURL, PublicPort: c.StorefrontPort},
		b.Tenant, b.Cache, svc.Themes, svc.Media, svc.Checkout, svc.Customers, ratelimit.New(b.Cache), b.Log)

	renderer.SetContent(svc.Content)
	renderer.SetSearch(svc.Search)
	renderer.SetFeatures(svc.Features)
	renderer.SetAnalytics(svc.Analytics)
	renderer.SetLaunchPreview(svc.Launchpad) // launch event previews (specs-v2/57)
	renderer.SetLoyalty(svc.Loyalty)         // rewards button and Liquid objects (specs-v2/50)
	renderer.SetApps(svc.Apps)               // app blocks, embeds and assets (specs-v2/43)
	go svc.Analytics.Run(ctx)                // buffered event writes; flushes on shutdown

	shop := chi.NewRouter()
	shop.Use(svc.Controls.StorefrontMiddleware) // platform maintenance page (31)
	shop.Use(render.LocaleMiddleware)
	// Headless storefronts (30 §1c): the token picks the store, and on a
	// store's own domain it must be that store's. No redirects or password page.
	shop.Route(storefrontapi.Prefix, svc.StorefrontAPI.Routes)
	shop.Group(func(r chi.Router) {
		r.Use(tenancy.StorefrontMiddleware(stores))
		r.Use(renderer.PrimaryDomain)
		// App proxies: /apps/<subpath>/… to the app (specs-v2/43).
		r.Use(svc.Apps.ProxyMiddleware(func(req *http.Request) *uuid.UUID {
			c, err := req.Cookie(customers.SessionCookie)
			if err != nil || c.Value == "" {
				return nil
			}
			sess, err := svc.Customers.SessionFor(req.Context(), c.Value)
			if err != nil {
				return nil
			}
			return &sess.CustomerID
		}))
		svc.Customers.StorefrontRoutes(r, ratelimit.New(b.Cache))
		svc.Checkout.StorefrontRoutes(r)
		svc.Payments.StorefrontRoutes(r)
		svc.Invoices.StorefrontRoutes(r)
		svc.Account.Routes(r)
		svc.Engage.StorefrontRoutes(r)
		svc.OrderChanges.StorefrontRoutes(r)
		svc.Preorders.StorefrontRoutes(r)
		svc.Analytics.StorefrontRoutes(r)
		svc.Marketing.StorefrontRoutes(r)
		svc.GiftCards.StorefrontRoutes(r)
		svc.Downloads.StorefrontRoutes(r)
		svc.Loyalty.StorefrontRoutes(r)
		// Checkout UI extensions' code and their app backend calls (specs-v2/43).
		svc.Apps.StorefrontRoutes(r)
		// The theme renders everything else (module 18): mounted last.
		renderer.Routes(r)
	})

	r := httpx.NewRouter("storefront", b.Log, b.Health)
	// Caddy's on-demand TLS asks here before getting a certificate (22 §3).
	askLimit := ratelimit.New(b.Cache)
	r.Get("/internal/domain-check", domains.AskHandler(
		func(ctx context.Context, host string) (bool, error) { return domains.Served(ctx, b.DB, host) },
		func(ctx context.Context, host string) bool {
			res, err := askLimit.Allow(ctx, "tls_ask:"+strings.ToLower(host), ratelimit.PerMinute(10, 10))
			return err != nil || res.Allowed
		}))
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
