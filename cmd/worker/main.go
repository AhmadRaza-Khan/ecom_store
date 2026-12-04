// Command worker runs River jobs: emails, webhooks, image processing, search
// indexing, exports, courier sync and scheduled jobs.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"

	"github.com/sooquna/sooquna/internal/adminapi"
	"github.com/sooquna/sooquna/internal/ai"
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/couriers"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/domains"
	"github.com/sooquna/sooquna/internal/engage"
	"github.com/sooquna/sooquna/internal/flows"
	"github.com/sooquna/sooquna/internal/giftcards"
	"github.com/sooquna/sooquna/internal/idempotency"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/inbox"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/invoices"
	"github.com/sooquna/sooquna/internal/launchpad"
	"github.com/sooquna/sooquna/internal/leads"
	"github.com/sooquna/sooquna/internal/loyalty"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/marketplaces"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/media/mediaproc"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/orgs"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/partner"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/boot"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/mailer"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/preorders"
	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/retention"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/storeexport"
	"github.com/sooquna/sooquna/internal/support"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/themegit"
	"github.com/sooquna/sooquna/internal/themestore"
	"github.com/sooquna/sooquna/internal/upsell"
	"github.com/sooquna/sooquna/internal/wacommerce"
)

type cfg struct {
	config.Common
	App     app.Config
	Mail    mailer.Config
	Storage storage.Config
	// MEDIA_WORKERS bounds concurrent image/video jobs (CPU and memory heavy).
	MediaWorkers int `env:"MEDIA_WORKERS" envDefault:"2"`
	// EVENT_WORKERS bounds concurrent domain-event deliveries.
	EventWorkers int `env:"EVENT_WORKERS" envDefault:"10"`
	// WEBHOOK_WORKERS bounds concurrent webhook deliveries (their own queue).
	WebhookWorkers int `env:"WEBHOOK_WORKERS" envDefault:"20"`
	// The worker has no public listener; health, metrics and pprof are internal.
	OpsAddr    string `env:"WORKER_OPS_ADDR" envDefault:"127.0.0.1:9082"`
	MaxWorkers int    `env:"WORKER_MAX_WORKERS" envDefault:"50"`
	// MODEL3D_URL: the 3D model service (deploy/model3d) that optimizes GLBs,
	// renders their posters and converts them to USDZ. Optional (specs-v2/68).
	Model3DURL string `env:"MODEL3D_URL"`
	// SMTP2GO_MARKETING_API_KEY: a separate sub-account for campaigns and
	// automations (27 §3); order email's key when empty.
	MarketingSMTP2GOKey string `env:"SMTP2GO_MARKETING_API_KEY"`

	// Identity is needed to look up recipients (owners, staff).
	AccountsURL    string `env:"ACCOUNTS_URL,required"`
	WebAuthnRPID   string `env:"WEBAUTHN_RP_ID,required"`
	EncryptionKeys string `env:"ENCRYPTION_KEYS,required"`
	Argon2         identity.Argon2Params
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "worker:", err)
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
	b, err := boot.Start(ctx, "worker", c.Common, db.Options{})
	if err != nil {
		return err
	}
	defer b.Close(context.WithoutCancel(ctx))

	if b.Platform == nil {
		return errors.New("worker: DATABASE_PLATFORM_URL is required (global maintenance jobs)")
	}
	mail, provider, err := mailer.New(c.Mail)
	if err != nil {
		return err
	}
	b.Log.Info("email provider", "provider", provider)

	workers := river.NewWorkers()
	river.AddWorker(workers, &jobs.HeartbeatWorker{})
	river.AddWorker(workers, &identity.SendEmailWorker{Mailer: mail, ArtBase: c.App.APIURL})
	river.AddWorker(workers, &leads.NotifyWorker{Mailer: mail})
	river.AddWorker(workers, &support.NotifyWorker{Mailer: mail})
	river.AddWorker(workers, &identity.LoginAttemptPartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &oauth.CleanupWorker{Pool: b.Platform.Pool()})
	river.AddWorker(workers, &audit.PartitionsWorker{Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &retention.Worker{Pool: b.Platform.Pool(), Log: b.Log})
	if err := mediaproc.StartVips(); err != nil {
		return fmt.Errorf("libvips: %w", err)
	}
	objects := storage.New(c.Storage)
	b.Health.Add("storage", objects.Ping)
	processor := &mediaproc.Processor{TDB: b.Tenant, Store: objects, RC: b.Cache, Fetcher: netsafe.New(netsafe.Options{}), Log: b.Log,
		Model3DURL: c.Model3DURL}
	processor.Register(workers)
	river.AddWorker(workers, &mediaproc.CleanupWorker{Pool: b.Platform.Pool(), Store: objects, Log: b.Log})
	river.AddWorker(workers, &mediaproc.PurgeWorker{Pool: b.Platform.Pool(), Store: objects, Log: b.Log})

	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return err
	}
	inserter, err := jobs.NewInsertClient(b.DB, b.Log) // services enqueue follow-up jobs
	if err != nil {
		return err
	}
	ids, err := identity.New(identity.Config{AccountsURL: c.AccountsURL, Argon2: c.Argon2, WebAuthnRPID: c.WebAuthnRPID, WebAuthnOrigins: []string{c.AccountsURL}},
		identity.Deps{DB: b.Platform, Cache: b.Cache, Jobs: inserter, Audit: audit.PlatformRecorder{Pool: b.Platform.Pool(), Log: b.Log},
			Keyring: keyring, Log: b.Log})
	if err != nil {
		return err
	}
	resolver := tenancy.NewResolver(b.DB, b.Cache, b.Log)
	svc := app.Build(c.App, app.Deps{Platform: b.Platform.Pool(), Tenant: b.Tenant, Cache: b.Cache, Jobs: inserter,
		Identity: ids, Resolver: resolver, Storage: objects, Argon2: c.Argon2, Keyring: keyring, Log: b.Log})
	river.AddWorker(workers, &notify.SendWorker{Notify: svc.Notify, Mailer: mail, Provider: provider})
	river.AddWorker(workers, &notify.WhatsAppWorker{Notify: svc.Notify})
	river.AddWorker(workers, &inbox.SendWorker{Inbox: svc.Inbox})
	river.AddWorker(workers, &notify.HealthWorker{Notify: svc.Notify, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &notify.PushWorker{Notify: svc.Notify})
	river.AddWorker(workers, &wacommerce.SyncWorker{WACommerce: svc.WACommerce})
	river.AddWorker(workers, &wacommerce.SweepWorker{Pool: b.Platform.Pool(), WACommerce: svc.WACommerce})
	river.AddWorker(workers, &wacommerce.BroadcastStartWorker{WACommerce: svc.WACommerce})
	river.AddWorker(workers, &wacommerce.BroadcastSendWorker{WACommerce: svc.WACommerce})
	river.AddWorker(workers, &wacommerce.BroadcastSweepWorker{Pool: b.Platform.Pool(), WACommerce: svc.WACommerce})
	river.AddWorker(workers, &store.ProvisionWorker{Store: svc.Stores})
	river.AddWorker(workers, &billing.TrialRemindersWorker{Billing: svc.Billing})
	river.AddWorker(workers, &billing.CycleWorker{Billing: svc.Billing})
	river.AddWorker(workers, &partner.ExpireTransfersWorker{Pool: b.Platform.Pool()})

	// Domain events (specs 00 §9): subscribers per module.
	var client *jobs.Client
	clientFn := func() *jobs.Client { return client }
	bus := outbox.NewBus()
	svc.Catalog.Subscribe(bus, resolver)
	svc.Customers.Subscribe(bus)
	render.Subscribe(bus, b.Cache) // storefront page cache purge
	svc.Search.Indexer().Subscribe(bus)
	svc.Invoices.Subscribe(bus)             // tax invoices and credit notes
	svc.Preorders.Subscribe(bus)            // pre-orders: release on restock, cancellations (specs-v2/52)
	svc.Marketplaces.Subscribe(bus)         // marketplaces: stock and price pushes, shipment confirmations (specs-v2/62)
	svc.Orgs.Subscribe(bus)                 // organizations: product sync from a source store (specs-v2/65)
	svc.Flows.Subscribe(bus)                // flow automation: workflows on the store's events (specs-v2/55)
	svc.Loyalty.Subscribe(bus)              // rewards: points on orders, refunds and reviews (specs-v2/50)
	svc.ThemeGit.Subscribe(bus)             // GitHub sync: admin theme changes committed back (specs-v2/47)
	svc.Engage.Subscribe(bus)               // store features: COD confirmation, review requests, back in stock
	svc.Analytics.Subscribe(bus)            // order facts and sales rollups
	svc.Analytics.SubscribeConversions(bus) // server-side purchase events
	svc.Marketing.Subscribe(bus)            // automations, email attribution, feed refresh
	svc.Downloads.Subscribe(bus)            // digital files open and are emailed when an order is paid
	svc.GiftCards.Subscribe(bus)            // cards for paid gift card orders
	svc.Apps.Subscribe(bus)                 // webhooks (every event that has a topic)
	svc.Apps.SetFetcher(adminapi.PublicResources(adminapi.ServiceDeps(svc)))
	adminapi.SetupGraphQLBulk(adminapi.ServiceDeps(svc)) // GraphQL bulk queries (specs-v2/56)
	svc.Search.Workers(workers, b.Platform.Pool())
	svc.AI.Register(workers) // AI Builder: batch results, retention
	if err := svc.Search.Indexer().Setup(ctx); err != nil {
		// Not fatal: storefront search falls back to the database until
		// Meilisearch is reachable; index jobs retry.
		b.Log.WarnContext(ctx, "search: index setup failed", "error", err)
	}
	bus.Register(workers, b.Tenant, clientFn, b.Log)
	runner := shell.Runner{TDB: b.Tenant, RC: b.Cache}
	svc.Catalog.RegisterWorkers(workers, resolver, clientFn, runner)
	river.AddWorker(workers, &inventory.ExpireReservationsWorker{Inventory: svc.Inventory})
	river.AddWorker(workers, &inventory.VerifyWorker{Inventory: svc.Inventory})
	river.AddWorker(workers, &inventory.DigestWorker{Inventory: svc.Inventory, Notify: svc.Notify})
	river.AddWorker(workers, &inventory.ImportWorker{Inventory: svc.Inventory, Runner: runner, Stores: resolver})
	river.AddWorker(workers, &idempotency.CleanupWorker{Pool: b.Platform.Pool()})
	river.AddWorker(workers, &customers.ImportWorker{Customers: svc.Customers, Runner: runner, Stores: resolver})
	river.AddWorker(workers, &customers.ExportWorker{Customers: svc.Customers, Runner: runner, Stores: resolver})
	river.AddWorker(workers, &customers.PrivacyExportWorker{Customers: svc.Customers, Stores: resolver})
	river.AddWorker(workers, &customers.SegmentsNightlyWorker{Customers: svc.Customers, Stores: resolver})
	river.AddWorker(workers, &customers.CleanupWorker{Customers: svc.Customers})
	river.AddWorker(workers, &shipping.ExpireSlotHoldsWorker{Shipping: svc.Shipping, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &checkout.SweepWorker{Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &invoices.SubmitWorker{Invoices: svc.Invoices, Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &couriers.TrackWorker{Couriers: svc.Couriers, Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &payments.ReconcileWorker{Payments: svc.Payments, Pool: b.Platform.Pool(), Log: b.Log})
	river.AddWorker(workers, &content.PublishWorker{Content: svc.Content, Pool: b.Platform.Pool(), Log: b.Log})
	svc.Domains.Workers(workers)
	river.AddWorker(workers, &theme.SnapshotWorker{Themes: svc.Themes, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &themegit.SyncWorker{Git: svc.ThemeGit})
	river.AddWorker(workers, &themegit.SweepWorker{Git: svc.ThemeGit})
	river.AddWorker(workers, &themestore.InstallWorker{Store: svc.ThemeStore})
	river.AddWorker(workers, &engage.SweepWorker{Engage: svc.Engage, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &upsell.SweepWorker{Upsell: svc.Upsell, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &preorders.SweepWorker{Preorders: svc.Preorders, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &launchpad.SweepWorker{Launchpad: svc.Launchpad, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &marketplaces.SyncWorker{Marketplaces: svc.Marketplaces, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &marketplaces.ImportWorker{Marketplaces: svc.Marketplaces, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &marketplaces.ReconcileWorker{Marketplaces: svc.Marketplaces})
	river.AddWorker(workers, &orgs.SyncWorker{Orgs: svc.Orgs, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &flows.SweepWorker{Flows: svc.Flows})
	river.AddWorker(workers, &loyalty.SweepWorker{Loyalty: svc.Loyalty})
	svc.Flows.Register(workers)
	river.AddWorker(workers, &analytics.RollupWorker{Analytics: svc.Analytics, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &analytics.RetentionWorker{Analytics: svc.Analytics, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &analytics.ScheduleWorker{Analytics: svc.Analytics, Notify: svc.Notify, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &analytics.ConversionWorker{Analytics: svc.Analytics})
	// Marketing email (campaigns, automations) can go through its own
	// provider account so bulk sending never affects order email reputation.
	marketingMail := mail
	if c.MarketingSMTP2GOKey != "" {
		mc := c.Mail
		mc.Provider, mc.SMTP2GOKey = "smtp2go", c.MarketingSMTP2GOKey
		if marketingMail, _, err = mailer.New(mc); err != nil {
			return err
		}
	}
	svc.Marketing.SetMailer(marketingMail)
	river.AddWorker(workers, &marketing.SweepWorker{Marketing: svc.Marketing, Pool: b.Platform.Pool()})
	river.AddWorker(workers, &marketing.SendWorker{Marketing: svc.Marketing})
	river.AddWorker(workers, &marketing.TestWorker{Marketing: svc.Marketing})
	river.AddWorker(workers, &giftcards.FulfilWorker{GiftCards: svc.GiftCards})
	river.AddWorker(workers, &apps.DeliverWorker{Apps: svc.Apps})
	river.AddWorker(workers, &apps.UpgradeWorker{Apps: svc.Apps})
	river.AddWorker(workers, &apps.AppBillingWorker{Apps: svc.Apps})
	river.AddWorker(workers, &apps.BulkWorker{Apps: svc.Apps})
	river.AddWorker(workers, &apps.MaintenanceWorker{Pool: b.Platform.Pool()})
	river.AddWorker(workers, &controls.KeywordScanWorker{Controls: svc.Controls})
	// Sample data (32): pictures are drawn as SVG and rasterized here.
	svc.Sample.SetRasterizer(func(svg []byte) ([]byte, error) { return mediaproc.RasterizeSVG(svg, 86) })
	svc.Sample.Register(workers)
	river.AddWorker(workers, &storeexport.Worker{Export: svc.StoreExport, Runner: runner, Stores: resolver})
	river.AddWorker(workers, &giftcards.SendWorker{GiftCards: svc.GiftCards, Pool: b.Platform.Pool()})
	// Module workers are registered here as they are built.

	client, err = jobs.NewWorkerClient(b.DB, b.Log, jobs.WorkerOptions{
		Workers: workers,
		PeriodicJobs: []*river.PeriodicJob{
			jobs.HeartbeatPeriodicJob(),
			identity.LoginAttemptPartitionsJob(),
			oauth.CleanupJob(),
			audit.PartitionsJob(),
			mediaproc.CleanupJob(),
			mediaproc.PurgeJob(),
			ai.RetentionJob(),
			billing.TrialRemindersJob(),
			billing.CycleJob(),
			partner.ExpireTransfersJob(),
			catalog.PublishScheduledJob(),
			catalog.ReconcileAllJob(),
			inventory.ExpireReservationsJob(),
			inventory.VerifyJob(),
			inventory.DigestJob(),
			idempotency.CleanupJob(),
			customers.SegmentsNightlyJob(),
			customers.CleanupJob(),
			shipping.ExpireSlotHoldsJob(),
			checkout.SweepJob(),
			payments.ReconcileJob(),
			wacommerce.SweepJob(),
			notify.HealthJob(),
			wacommerce.BroadcastSweepJob(),
			couriers.TrackJob(),
			invoices.SubmitJob(),
			content.PublishJob(),
			domains.MonitorJob(),
			search.DriftJob(),
			theme.SnapshotJob(),
			themegit.SweepJob(),
			engage.SweepJob(),
			upsell.SweepJob(),
			preorders.SweepJob(),
			launchpad.SweepJob(),
			marketplaces.SyncJob(),
			marketplaces.ImportJob(),
			marketplaces.ReconcileJob(),
			orgs.SyncJob(),
			flows.SweepJob(),
			loyalty.SweepJob(),
			marketing.SweepJob(),
			giftcards.SendJob(),
			apps.MaintenanceJob(),
			apps.AppBillingJob(),
			controls.KeywordScanJob(),
			analytics.RollupJob(),
			analytics.RetentionJob(),
			retention.Job(),
			analytics.ScheduleJob(),
		},
		MaxWorkers: c.MaxWorkers,
		Queues:     map[string]int{media.QueueMedia: c.MediaWorkers, outbox.QueueEvents: c.EventWorkers, apps.QueueWebhooks: c.WebhookWorkers},
	})
	if err != nil {
		return err
	}
	processor.Jobs = client // follow-up jobs (AVIF) are enqueued by the same client
	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("worker: start river: %w", err)
	}

	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return httpx.Serve(gctx, b.Log, b.Health,
			httpx.ShutdownOptions{Timeout: c.ShutdownTimeout},
			httpx.NewServer(c.OpsAddr, httpx.OpsHandler(b.Health), b.Log))
	})
	g.Go(func() error {
		<-gctx.Done()
		// Soft stop: finish in-flight jobs; hard-cancel them if they exceed the timeout.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.ShutdownTimeout)
		defer cancel()
		b.Log.Info("shutdown: stopping river")
		if err := client.Stop(sctx); err != nil {
			b.Log.Warn("shutdown: soft stop timed out, cancelling jobs", slog.Any("error", err))
			hctx, hcancel := context.WithTimeout(context.WithoutCancel(ctx), c.ShutdownTimeout)
			defer hcancel()
			return client.StopAndCancel(hctx)
		}
		return nil
	})
	return g.Wait()
}
