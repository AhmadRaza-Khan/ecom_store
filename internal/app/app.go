// Package app assembles the domain services shared by cmd/api and cmd/worker,
// so both processes wire modules (and their cross-module hooks) identically.
package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	gqlstorefront "github.com/sooquna/sooquna/internal/gql/storefront"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/ai"
	"github.com/sooquna/sooquna/internal/ai/aiconfig"
	"github.com/sooquna/sooquna/internal/ai/llm"
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/appstore"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/billing/skipcashgw"
	"github.com/sooquna/sooquna/internal/bundles"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/combined"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/couriers"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/domains"
	"github.com/sooquna/sooquna/internal/downloads"
	"github.com/sooquna/sooquna/internal/engage"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/flows"
	"github.com/sooquna/sooquna/internal/giftcards"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/inbox"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/invoices"
	"github.com/sooquna/sooquna/internal/launchpad"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/loyalty"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/marketplaces"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orderchanges"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/orgs"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/partner"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/github"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/pdf"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/pos"
	"github.com/sooquna/sooquna/internal/preorders"
	"github.com/sooquna/sooquna/internal/render"
	"github.com/sooquna/sooquna/internal/sample"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/storeexport"
	"github.com/sooquna/sooquna/internal/storefrontapi"
	"github.com/sooquna/sooquna/internal/tax"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/themegit"
	"github.com/sooquna/sooquna/internal/themestore"
	"github.com/sooquna/sooquna/internal/upsell"
	"github.com/sooquna/sooquna/internal/wacommerce"
)

// Config is shared by api and worker (env).
type Config struct {
	AdminURL string `env:"ADMIN_URL,required"`
	// STOREFRONT_DOMAIN: stores live at {handle}.{domain} (sooquna.store).
	StorefrontDomain string `env:"STOREFRONT_DOMAIN,required"`
	// TRIAL_ALLOWS_LAUNCH lets trial stores remove their password (specs 06 §5).
	TrialAllowsLaunch bool `env:"TRIAL_ALLOWS_LAUNCH" envDefault:"false"`
	// STOREFRONT_PUBLIC_PORT: local only (Caddy listens on 8443).
	StorefrontPort string `env:"STOREFRONT_PUBLIC_PORT"`
	// GOTENBERG_URL renders PDFs (purchase orders, later invoices).
	GotenbergURL string `env:"GOTENBERG_URL"`
	// API_URL hosts inbound payment webhooks.
	APIURL string `env:"API_URL"`
	// LAUNCH_WARMUP: after a launch event starts or ends, its store's top
	// pages are fetched once so they're cached again (specs-v2/57).
	LaunchWarmup bool `env:"LAUNCH_WARMUP" envDefault:"true"`
	// Sooquna's Amazon SP-API app (specs-v2/62), when it has one: merchants
	// then connect with "Authorize on Amazon". Without it they enter their
	// own (self-authorized) SP-API credentials.
	AmazonAppID        string `env:"AMAZON_SPAPI_APP_ID"`
	AmazonClientID     string `env:"AMAZON_LWA_CLIENT_ID"`
	AmazonClientSecret string `env:"AMAZON_LWA_CLIENT_SECRET"`
	AmazonAppDraft     bool   `env:"AMAZON_SPAPI_APP_DRAFT" envDefault:"true"`
	// The Sooquna GitHub App (specs-v2/47): themes kept in sync with GitHub
	// branches. Without GITHUB_APP_ID the feature is off.
	GitHubAppID         string `env:"GITHUB_APP_ID"`
	GitHubAppSlug       string `env:"GITHUB_APP_SLUG" envDefault:"sooquna"`
	GitHubClientID      string `env:"GITHUB_APP_CLIENT_ID"`
	GitHubClientSecret  string `env:"GITHUB_APP_CLIENT_SECRET"`
	GitHubPrivateKey    string `env:"GITHUB_APP_PRIVATE_KEY"`
	GitHubWebhookSecret string `env:"GITHUB_WEBHOOK_SECRET"`
	GitHubAPIURL        string `env:"GITHUB_API_URL"` // tests and GitHub Enterprise
	GitHubWebURL        string `env:"GITHUB_WEB_URL"`
	// DocsURL is the API reference (deprecation Link headers).
	DocsURL string `env:"DOCS_URL" envDefault:"https://sooquna.com/docs/api"`
	// Custom domains (specs 22): where merchants point their DNS, which
	// resolvers verification asks, and (locally) trusting Caddy's own CA.
	IngressIPv4        []string `env:"INGRESS_IPV4" envSeparator:","`
	IngressIPv6        []string `env:"INGRESS_IPV6" envSeparator:","`
	DomainsCNAMETarget string   `env:"DOMAINS_CNAME_TARGET"`
	DomainsDNSServers  []string `env:"DOMAINS_DNS_SERVERS" envSeparator:","`
	DomainsInsecureTLS bool     `env:"DOMAINS_WARMUP_INSECURE" envDefault:"false"`
	// Search (specs 25). No MEILI_URL: storefront search falls back to the database.
	// GOOGLE_SAFE_BROWSING_KEY: newly connected domains are looked up (34 T7).
	SafeBrowsingKey string `env:"GOOGLE_SAFE_BROWSING_KEY"`
	MeiliURL        string `env:"MEILI_URL"`
	// SearchEmbedder turns on smart (meaning-based) search: "" or "huggingface" (specs-v2/54).
	SearchEmbedder    string `env:"SEARCH_EMBEDDER"`
	MeiliKey          string `env:"MEILI_MASTER_KEY"`
	MeiliPublicURL    string `env:"MEILI_PUBLIC_URL"`
	SearchIndexPrefix string `env:"SEARCH_INDEX_PREFIX"`
	// DEEPL_API_KEY enables automatic translation (specs 28 §2).
	DeepLKey string `env:"DEEPL_API_KEY"`
	// ImageToolsURL is the background-removal service (rembg) the worker
	// calls for AI image tools; empty turns them off (specs-v2/54).
	ImageToolsURL string `env:"IMAGE_TOOLS_URL"`
	// Event destinations (specs-v2/67): the platform's AWS and Google Cloud
	// identities for webhooks into EventBridge and Pub/Sub (optional).
	Destinations apps.DestinationsConfig
	// ANTHROPIC_API_KEY turns the AI Builder on (backend only; never sent to
	// the browser). AI_CONFIG_FILE replaces the embedded model/price/credit
	// config (internal/ai/aiconfig/ai-models.yaml).
	AnthropicKey string `env:"ANTHROPIC_API_KEY"`
	AIConfigFile string `env:"AI_CONFIG_FILE"`
	Billing      BillingConfig
	// Push to staff devices (specs-v2/44): VAPID keys, Expo token.
	Push notify.PushConfig
}

// BillingConfig: how Sooquna collects its subscriptions (specs 29). Without
// SkipCash keys, merchants can't pay by card (ops can still bill by
// invoice and bank transfer).
type BillingConfig struct {
	SkipCashClientID   string `env:"BILLING_SKIPCASH_CLIENT_ID"`
	SkipCashKeyID      string `env:"BILLING_SKIPCASH_KEY_ID"`
	SkipCashKeySecret  string `env:"BILLING_SKIPCASH_KEY_SECRET"`
	SkipCashWebhookKey string `env:"BILLING_SKIPCASH_WEBHOOK_KEY"`
	// BILLING_SKIPCASH_LIVE=true charges real cards; otherwise SkipCash's sandbox.
	SkipCashLive bool `env:"BILLING_SKIPCASH_LIVE" envDefault:"false"`
	// Tax on Sooquna's invoices in basis points (Qatar: 0).
	TaxRateBP       int64 `env:"BILLING_TAX_RATE_BP" envDefault:"0"`
	FreezeAfterDays int   `env:"BILLING_FREEZE_AFTER_DAYS" envDefault:"14"`
	CloseAfterDays  int   `env:"BILLING_CLOSE_AFTER_DAYS" envDefault:"60"`
	MaxFailed       int   `env:"BILLING_MAX_FAILED_CHARGES" envDefault:"3"`
	// A trial that ends without a plan goes into dunning (frozen after FreezeAfterDays).
	RequirePaymentAfterTrial bool   `env:"BILLING_REQUIRE_PAYMENT_AFTER_TRIAL" envDefault:"true"`
	CompanyName              string `env:"BILLING_COMPANY_NAME" envDefault:"Cyberboost LLC"`
	CompanyAddress           string `env:"BILLING_COMPANY_ADDRESS" envDefault:"Doha, Qatar"`
	CompanyLicence           string `env:"BILLING_COMPANY_LICENCE" envDefault:"03085"`
	CompanyTaxID             string `env:"BILLING_COMPANY_TAX_ID"`
	CompanyEmail             string `env:"BILLING_COMPANY_EMAIL" envDefault:"billing@sooquna.com"`
}

type Deps struct {
	Platform *pgxpool.Pool // sooquna_platform
	Tenant   *db.TenantDB
	Cache    redis.Cmdable
	Jobs     *jobs.Client
	Identity *identity.Service
	Resolver *tenancy.Resolver
	Storage  *storage.Store
	Argon2   identity.Argon2Params // customer passwords (storefront realm)
	IPSource httpx.ClientIPSource
	Keyring  crypto.Keyring // encrypts payment credentials
	Log      *slog.Logger
}

type Services struct {
	// The tenant database and cache, for the GraphQL APIs (specs-v2/56).
	Tenant        *db.TenantDB
	Cache         redis.Cmdable
	Billing       *billing.Service
	Authz         *authz.Service
	Notify        *notify.Service
	Inbox         *inbox.Service
	WACommerce    *wacommerce.Service
	Stores        *store.Service
	Partner       *partner.Service
	Media         *media.Service
	Catalog       *catalog.Service
	Inventory     *inventory.Service
	Customers     *customers.Service
	Tax           *tax.Service
	Discounts     *discounts.Service
	Shipping      *shipping.Service
	Checkout      *checkout.Service
	Payments      *payments.Service
	Orders        *orders.Service
	Couriers      *couriers.Service
	Invoices      *invoices.Service
	Features      *features.Service
	Account       *account.Service
	Engage        *engage.Service
	OrderChanges  *orderchanges.Service // customers change or cancel their orders (specs-v2/60)
	Upsell        *upsell.Service       // post-purchase offers (specs-v2/61)
	Bundles       *bundles.Service      // bundles and mix-and-match boxes (specs-v2/51)
	Combined      *combined.Service     // combined listings (specs-v2/64)
	Preorders     *preorders.Service    // pre-orders and deposits (specs-v2/52)
	Launchpad     *launchpad.Service    // timed sale events and scheduled theme publishing (specs-v2/57)
	Marketplaces  *marketplaces.Service // Amazon (and noon) listings and orders (specs-v2/62)
	Orgs          *orgs.Service         // multi-store organizations (specs-v2/65)
	POS           *pos.Service          // point of sale (specs-v2/39)
	Flows         *flows.Service        // flow automation (specs-v2/55)
	Loyalty       *loyalty.Service      // rewards and referrals (specs-v2/50)
	Analytics     *analytics.Service
	Marketing     *marketing.Service
	GiftCards     *giftcards.Service
	Downloads     *downloads.Service
	Apps          *apps.Service
	StorefrontAPI *storefrontapi.Service
	Controls      *controls.Service
	Themes        *theme.Service
	ThemeGit      *themegit.Service   // GitHub sync (specs-v2/47)
	ThemeStore    *themestore.Service // the theme store (specs-v2/47)
	AppStore      *appstore.Service   // Sooquna's apps (specs-v2/43)
	Content       *content.Service
	Domains       *domains.Service
	Search        *search.Service
	Localize      *localize.Service
	AI            *ai.Service
	Sample        *sample.Service
	StoreExport   *storeexport.Service
}

func Build(c Config, d Deps) *Services {
	bill := billing.NewService(d.Platform, d.Cache, d.Log)
	az := authz.NewService(authz.Config{AdminURL: c.AdminURL}, d.Tenant, d.Cache, d.Identity, d.Jobs, bill, d.Log)
	n := notify.NewService(d.Tenant, d.Platform, d.Jobs, d.Cache, d.Identity, az, d.Log)
	st := store.NewService(store.Config{StorefrontDomain: c.StorefrontDomain, AdminURL: c.AdminURL, TrialAllowsLaunch: c.TrialAllowsLaunch,
		StorefrontPort: c.StorefrontPort},
		d.Platform, d.Tenant, d.Cache, d.Jobs, d.Identity, bill, n, d.Resolver, d.Log)
	p := partner.NewService(d.Platform, d.Tenant, d.Jobs, d.Identity, az, bill, n, st, d.Resolver, c.AdminURL, d.Log)
	ms := media.NewService(d.Tenant, d.Storage, d.Jobs, d.Cache, bill, d.Log)
	st.SetEmailLogo(ms.EmailLogo)
	cat := catalog.NewService(d.Tenant, d.Platform, d.Jobs, d.Cache, ms, d.Log)
	bill.SetNotifier(n)
	var billPDF billing.PDFRenderer
	if c.GotenbergURL != "" {
		billPDF = pdf.New(c.GotenbergURL)
	}
	b := c.Billing
	bill.Configure(billing.Config{AdminURL: c.AdminURL, APIURL: c.APIURL, TaxRateBP: b.TaxRateBP, FreezeAfterDays: b.FreezeAfterDays,
		CloseAfterDays: b.CloseAfterDays, MaxFailedCharges: b.MaxFailed, RequirePaymentAfterTrial: b.RequirePaymentAfterTrial,
		Company: billing.Company{Name: b.CompanyName, Address: b.CompanyAddress, Licence: b.CompanyLicence, TaxID: b.CompanyTaxID, Email: b.CompanyEmail}},
		d.Resolver, billPDF)
	// SkipCash credentials: set in the ops console (sandbox and production);
	// the environment's are the fallback.
	bill.SetGatewaySource(d.Keyring, skipcashgw.Factory, billing.GatewayCreds{ClientID: b.SkipCashClientID, KeyID: b.SkipCashKeyID,
		KeySecret: b.SkipCashKeySecret, WebhookKey: b.SkipCashWebhookKey}, b.SkipCashLive)
	n.SetStores(st)
	n.SetPush(c.Push)
	st.SetOrgs(p)
	ctl := controls.NewService(d.Platform, d.Log)
	st.SetScreener(ctl)
	inv := inventory.NewService(inventory.Config{GotenbergURL: c.GotenbergURL}, d.Tenant, d.Platform, d.Jobs, d.Cache, bill, ms, d.Log)
	cat.SetInventory(inv)
	st.RegisterStep(inv.ProvisioningStep())
	st.RegisterGuideCheck("add_product", cat.HasProducts)
	cust := customers.NewService(customers.Config{StorefrontURL: st.StorefrontURL, Argon2: d.Argon2, ClientIPSource: d.IPSource},
		d.Tenant, d.Platform, d.Jobs, d.Cache, cat, ms, n, d.Identity, d.Log)
	st.RegisterStep(cust.ProvisioningStep())
	tx := tax.NewService(d.Tenant, cat, d.Log)
	st.RegisterStep(tx.ProvisioningStep())
	sh := shipping.NewService(d.Tenant, cat, inv, d.Log)
	st.RegisterStep(sh.ProvisioningStep())
	st.RegisterGuideCheck("setup_shipping", sh.HasDeliveryMethod)
	st.RegisterLaunchCheck("shipping", sh.HasDeliveryMethod)
	disc := discounts.NewService(d.Tenant, d.Jobs, cat, cust, d.Log)
	co := checkout.NewService(checkout.Config{ClientIPSource: d.IPSource, StorefrontURL: st.StorefrontURL},
		d.Tenant, d.Cache, cat, inv, cust, tx, disc, sh, d.Log)
	// Bundles and mix-and-match boxes (specs-v2/51): expanded into their
	// components right after the base prices, before discounts.
	bnd := bundles.NewService(d.Tenant, cat, outbox.Emitter{Jobs: d.Jobs}, d.Log)
	cmb := combined.NewService(d.Tenant, outbox.Emitter{Jobs: d.Jobs}, d.Log)
	if err := co.InsertPricingStage("lines", bnd.Stage(inv)); err != nil {
		panic(err)
	}
	pay := payments.NewService(payments.Config{StorefrontURL: st.StorefrontURL, APIURL: c.APIURL}, d.Tenant, d.Platform, d.Keyring, co, d.Resolver, d.Log)
	pay.SetEvents(outbox.Emitter{Jobs: d.Jobs})
	co.SetEvents(outbox.Emitter{Jobs: d.Jobs})
	st.RegisterGuideCheck("setup_payments", pay.HasPaymentMethod)
	themes := theme.NewService(d.Tenant, d.Cache, d.Jobs, d.Log)
	themes.SetLiquidSpec(func() any { return render.LiquidSpec() })
	gh, err := github.New(github.Config{AppID: c.GitHubAppID, Slug: c.GitHubAppSlug, ClientID: c.GitHubClientID, ClientSecret: c.GitHubClientSecret,
		PrivateKey: c.GitHubPrivateKey, API: c.GitHubAPIURL, Web: c.GitHubWebURL}, nil)
	if err != nil {
		d.Log.Error("GitHub sync is off: the GitHub App's settings are invalid", "error", err)
		gh = nil
	}
	themeGit := themegit.NewService(gh, themegit.Config{AdminURL: c.AdminURL,
		CallbackURL:   strings.TrimRight(c.APIURL, "/") + "/public/v1/github/callback",
		WebhookSecret: c.GitHubWebhookSecret}, d.Tenant, d.Platform, d.Cache, d.Jobs, themes, d.Resolver, d.Log)
	themeStore := themestore.NewService(themestore.Config{AdminURL: c.AdminURL, StorefrontURL: st.StorefrontURL}, d.Platform, d.Tenant, themes, bill,
		d.Jobs, d.Resolver, d.Log)
	cont := content.NewService(content.Config{AdminURL: c.AdminURL, Argon2: d.Argon2}, d.Tenant, d.Cache, d.Jobs, ms, n, d.Log)
	cat.SetRedirector(cont)
	st.RegisterStep(cont.ProvisioningStep())
	dom := domains.NewService(domains.Config{StorefrontDomain: c.StorefrontDomain, StorefrontPort: c.StorefrontPort, AdminURL: c.AdminURL,
		IngressIPv4: c.IngressIPv4, IngressIPv6: c.IngressIPv6, CNAMETarget: c.DomainsCNAMETarget, DNSServers: c.DomainsDNSServers,
		WarmupInsecure: c.DomainsInsecureTLS}, d.Platform, d.Tenant, d.Cache, d.Jobs, d.Resolver, n, d.Log)
	if c.SafeBrowsingKey != "" {
		ctl.SetSafeBrowsing(c.SafeBrowsingKey)
	}
	dom.SetBlocklist(ctl)
	pay.SetAvailability(ctl.PaymentAllowed)
	st.RegisterStep(dom.ProvisioningStep())
	srch := search.NewService(search.Config{MeiliURL: c.MeiliURL, MeiliKey: c.MeiliKey, MeiliPublicURL: c.MeiliPublicURL,
		IndexPrefix: c.SearchIndexPrefix, Embedder: c.SearchEmbedder}, d.Tenant, d.Jobs, d.Log)
	st.RegisterStep(themes.ProvisioningStep())
	ord := orders.NewService(orders.Config{StorefrontURL: st.StorefrontURL, AdminURL: c.AdminURL}, d.Tenant, d.Jobs, cat, inv, cust, disc, tx, sh, n, co, d.Log)
	st.RegisterLaunchCheck("payments", pay.HasPaymentMethod)
	// The rest of the setup guide (specs 06 §4) and the policies launch check.
	st.RegisterGuideCheck("customize_theme", themes.IsCustomized)
	st.RegisterGuideCheck("add_domain", dom.HasCustomDomain)
	st.RegisterGuideCheck("review_policies", cont.PoliciesReviewed)
	st.RegisterGuideCheck("test_order", ord.HasRealOrder)
	st.RegisterLaunchCheck("policies", cont.HasRequiredPolicies)
	cour := couriers.NewService(couriers.Config{APIURL: c.APIURL}, d.Tenant, d.Platform, d.Keyring, ord, d.Resolver, d.Log)
	cour.SetAvailability(ctl.CourierAllowed)
	sh.SetQuoter(cour)
	invs := invoices.NewService(invoices.Config{GotenbergURL: c.GotenbergURL, StorefrontURL: st.StorefrontURL}, d.Tenant, ord, n, d.Resolver, d.Log)
	co.SetInvoiceLinks(invs.CheckoutLinks)
	co.SetDraftInvoices(ord)
	pay.SetDrafts(draftPayer{ord})
	pay.SetChanges(changePayer{ord}) // customers' paid order edits (specs-v2/60)
	feat := features.NewService(d.Tenant, d.Cache, d.Jobs, bill, d.Log)
	appStore := appstore.NewService(d.Tenant, feat, pay, cour)
	themes.SetFeatures(func(ctx context.Context, tx db.TenantTx) (map[string]bool, error) {
		set, err := feat.Enabled(ctx, tx)
		return set.Keys(), err
	})
	n.SetWhatsApp(d.Keyring, func(ctx context.Context, tx db.TenantTx, typ string) bool {
		set, err := feat.Enabled(ctx, tx)
		if err != nil {
			return false
		}
		switch typ {
		case "cod_confirmation":
			return set.On(features.CODConfirmation) && set.Bool(features.CODConfirmation, "whatsapp")
		case "back_in_stock":
			return set.On(features.BackInStock) && set.Bool(features.BackInStock, "whatsapp")
		case "abandoned_checkout":
			return set.On(features.AbandonedCart) && set.Bool(features.AbandonedCart, "whatsapp")
		}
		return set.On(features.OrderNotifications)
	}, st.StorefrontURL, c.APIURL)
	// The shared WhatsApp inbox (specs-v2/58): notify hands it what arrives
	// on the store's number.
	inb := inbox.NewService(d.Tenant, d.Cache, d.Jobs, feat, n, az, d.Log)
	inb.SetStores(d.Resolver)
	inb.SetEvents(outbox.Emitter{Jobs: d.Jobs})
	n.SetWhatsAppInbox(inb)
	acct := account.NewService(account.Config{ClientIPSource: d.IPSource}, d.Tenant, cust, ord, co, feat, ratelimit.New(d.Cache), d.Log)
	acct.SetInvoiceLinks(invs.CheckoutLinks)
	eng := engage.NewService(engage.Config{ClientIPSource: d.IPSource, StorefrontURL: st.StorefrontURL}, d.Tenant, feat, n, ord, cust, acct,
		d.Resolver, d.Jobs, ratelimit.New(d.Cache), d.Log)
	// COD confirmation buttons in WhatsApp (specs-v2/58 §2b): replies go
	// through the inbox when it's on.
	eng.SetReplier(inb)
	eng.SetMedia(ms)       // review photos (specs-v2/48)
	eng.SetDiscounts(disc) // photo-review thank-you codes
	n.AddWhatsAppHandler(eng)
	co.SetGiftMessages(eng.GiftMessages)
	an := analytics.NewService(analytics.Config{ClientIPSource: d.IPSource, AdminURL: c.AdminURL, StorefrontURL: st.StorefrontURL},
		d.Tenant, d.Platform, d.Cache, d.Jobs, d.Keyring, d.Resolver, d.Log)
	co.SetTracker(an)
	// The order page's "Change or cancel" card (specs-v2/60).
	och := orderchanges.NewService(orderchanges.Config{ClientIPSource: d.IPSource}, d.Tenant, ord, cust, pay, n, ratelimit.New(d.Cache), acct, d.Log)
	// Post-purchase offers (specs-v2/61): one offer between payment and
	// the thank-you page, added to the same order.
	ups := upsell.NewService(d.Tenant, ord, pay, cust, cat, feat, d.Resolver, d.Log)
	// Pre-orders and deposits (specs-v2/52).
	pre := preorders.NewService(d.Tenant, ord, pay, n, feat, d.Resolver, acct, d.Log)
	co.SetPreorderRules(pre.Rules)
	pay.SetBalances(pre)
	co.SetPostPurchase(ups)
	// Marketplaces (specs-v2/62): one catalog and stock pool on Amazon.
	mkp := marketplaces.NewService(d.Tenant, d.Platform, d.Cache, d.Keyring, inv, ord, n, bill, outbox.Emitter{Jobs: d.Jobs}, d.Resolver, d.Log)
	mkp.SetMedia(ms)
	if c.AmazonAppID != "" {
		mkp.SetOAuth(marketplaces.OAuthConfig{AppID: c.AmazonAppID, ClientID: c.AmazonClientID, ClientSecret: c.AmazonClientSecret,
			RedirectURL: strings.TrimRight(c.APIURL, "/") + "/public/v1/channels/amazon/callback", Draft: c.AmazonAppDraft}, c.AdminURL)
	}
	// Launch events and scheduled theme publishing (specs-v2/57).
	lp := launchpad.NewService(d.Tenant, d.Platform, d.Cache, cat, themes, n, outbox.Emitter{Jobs: d.Jobs}, d.Resolver, d.Log)
	if c.LaunchWarmup {
		warm := &http.Client{Timeout: 15 * time.Second}
		lp.SetStorefront(st.StorefrontURL, func(ctx context.Context, url string) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			req.Header.Set("User-Agent", "Sooquna-Warmup/1")
			res, err := warm.Do(req)
			if err != nil {
				return err
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4<<20))
			return res.Body.Close()
		})
	}
	pay.SetOffers(ups) // offers paid with the saved card, on the provider's page
	gc := giftcards.NewService(giftcards.Config{ClientIPSource: d.IPSource, StorefrontURL: st.StorefrontURL}, d.Tenant, d.Platform, feat, n, ord, acct,
		d.Resolver, d.Keyring, d.Jobs, ratelimit.New(d.Cache), d.Log)
	co.SetGiftCards(gc)
	ord.SetGiftCards(gc)
	// Digital products: files sold with a product, downloaded from the order page (specs 13 §5).
	dl := downloads.NewService(downloads.Config{StorefrontURL: st.StorefrontURL}, d.Tenant, ms, n, acct, d.Resolver, d.Log)
	ord.SetDownloads(dl)
	loy := loyalty.NewService(loyalty.Config{StorefrontURL: st.StorefrontURL, ClientIPSource: d.IPSource}, d.Tenant, d.Platform, d.Resolver, disc, cust,
		cat, n, acct, d.Jobs, ratelimit.New(d.Cache), d.Log)
	co.SetLoyalty(loy)
	apiURL := c.APIURL
	if apiURL == "" {
		apiURL = c.AdminURL
	}
	appSvc := apps.NewService(apps.Config{ClientIPSource: d.IPSource, AdminURL: c.AdminURL, APIURL: apiURL, DocsURL: c.DocsURL,
		StorefrontURL: st.StorefrontURL}, d.Tenant, d.Platform, d.Cache, d.Keyring, d.Jobs, n, d.Resolver, bill, ratelimit.New(d.Cache), d.Storage, d.Log)
	themes.SetApps(appSvc.ThemeApps) // app blocks in the theme editor (specs-v2/43)
	// Apps' functions at checkout and in stock allocation (specs-v2/43 §4).
	co.SetFunctions(appSvc)
	appSvc.SetBilling(bill) // app charges on the apps bill (specs-v2/43 §6)
	// Checkout UI extensions and app pixels (specs-v2/43 §5); checkout pages
	// feed the customer events sandbox (26).
	co.SetUIExtensions(appSvc)
	co.SetPixels(an)
	an.SetAppPixels(appSvc.AppPixels)
	appSvc.SetPixelsChanged(an.PurgePixels)
	inv.SetRouter(co.FulfillmentRouter())
	if err := appSvc.SetDestinations(c.Destinations); err != nil {
		d.Log.Error("event destinations not set up", slog.Any("error", err)) // HTTPS webhooks still work
	}
	sfAPI := storefrontapi.NewService(storefrontapi.Config{ClientIPSource: d.IPSource, StorefrontURL: st.StorefrontURL},
		d.Tenant, appSvc, co, cust, srch, ms, d.Resolver, ratelimit.New(d.Cache), d.Log)
	sfAPI.SetGraphQL(gqlstorefront.Handler(sfAPI, d.Cache)) // Storefront GraphQL (specs-v2/56)
	mkt := marketing.NewService(marketing.Config{ClientIPSource: d.IPSource, AdminURL: c.AdminURL, StorefrontURL: st.StorefrontURL},
		d.Tenant, d.Platform, d.Cache, feat, n, disc, cust, co, ms, d.Resolver, bill, d.Jobs, ratelimit.New(d.Cache), d.Log)
	// The WhatsApp catalog (specs-v2/58 e): carts in chats become drafts.
	wac := wacommerce.NewService(d.Tenant, d.Jobs, n, mkt, ord, feat, d.Resolver, d.Log)
	mkp.SetMarketing(mkt) // catalog channels take the feeds' product items (specs-v2/63)
	// Multi-store organizations (specs-v2/65): store data only through
	// per-store queries under the member's own permissions.
	org := orgs.NewService(d.Platform, d.Tenant, az, d.Identity, an, cat, cont, d.Resolver, d.Log)
	posSvc := pos.NewService(d.Platform, d.Tenant, d.Resolver, az, d.Identity, ord, gc, cust, ms, bill, invs, d.Argon2, d.Log)
	flowSvc := flows.NewService(flows.Config{StorefrontURL: st.StorefrontURL, AdminURL: c.AdminURL}, d.Tenant, d.Platform, d.Resolver, az, d.Identity,
		ord, cust, cat, inv, disc, n, bill, d.Jobs, d.Log)
	wac.SetReplier(inb)
	ord.SetConversations(inb) // orders from WhatsApp chats (specs-v2/58 f)
	// WhatsApp broadcasts (specs-v2/58 g): checkout's phone marketing box
	// covers WhatsApp while the feature is on.
	wac.SetCustomers(cust)
	waMarketing := func(ctx context.Context, tx db.TenantTx) bool {
		set, err := feat.Enabled(ctx, tx)
		return err == nil && set.On(features.WhatsAppBroadcasts)
	}
	co.SetWhatsAppMarketing(waMarketing)
	ord.SetWhatsAppMarketing(waMarketing)
	n.AddWhatsAppHandler(wac)
	aiCfg, err := aiconfig.Load(c.AIConfigFile)
	var model llm.Client
	if err != nil {
		d.Log.Error("ai: config unreadable; AI Builder is off", "error", err)
		aiCfg = aiconfig.Default()
	} else if a := llm.NewAnthropic(c.AnthropicKey); a != nil {
		model = a
	}
	// Automatic translation: DeepL, the AI with the store's glossary, or
	// both (the store's AI settings choose; specs-v2/54).
	var mt localize.Translator
	mtRouter := &ai.MT{}
	if dl := localize.NewDeepL(c.DeepLKey); dl != nil {
		mtRouter.Fallback = dl
	}
	if mtRouter.Fallback != nil || model != nil {
		mt = mtRouter
	}
	loc := localize.NewService(d.Tenant, d.Platform, d.Cache, d.Resolver, bill, mt, d.Log)
	loc.RegisterSeeder(content.SeedTranslations)
	st.RegisterStep(loc.ProvisioningStep())
	smp := sample.NewService(d.Tenant, d.Platform, d.Cache, d.Jobs, d.Resolver, sample.Deps{Catalog: cat, Inventory: inv, Customers: cust,
		Discounts: disc, Content: cont, Media: ms, Orders: ord, Localize: loc, Shipping: sh, Analytics: an}, d.Log)
	st.RegisterStep(smp.ProvisioningStep()) // last: it needs the location, menus and languages
	// "Remove sample data" leads the guide while sample data is there; the
	// item is done once it's gone.
	st.RegisterGuideItem(store.GuideItem{Key: "remove_sample_data", Path: "",
		Shows: smp.HasSampleData,
		Check: func(ctx context.Context, id uuid.UUID) (bool, error) {
			has, err := smp.HasSampleData(ctx, id)
			return !has, err
		}}, true)
	aiSvc := ai.NewService(ai.Deps{Tenant: d.Tenant, Cache: d.Cache, Jobs: d.Jobs, Model: model, Config: aiCfg, Themes: themes,
		Catalog: cat, Content: cont, Localize: loc, Billing: bill, StorefrontURL: st.StorefrontURL, Stores: d.Resolver, Authz: az,
		Platform: d.Platform, Log: d.Log, Controls: ctl, Media: ms, Analytics: an, ImageTools: c.ImageToolsURL})
	mtRouter.AI = aiSvc
	srch.SetSmartSearch(aiSvc.SmartSearchOn)
	aiSvc.SetSmartSearchAvailable(srch.SmartSearchAvailable)
	return &Services{Tenant: d.Tenant, Cache: d.Cache, AI: aiSvc, StoreExport: storeexport.NewService(d.Tenant, d.Jobs, d.Storage, d.Log), Sample: smp, Billing: bill, Authz: az, Notify: n, Inbox: inb, WACommerce: wac, Stores: st, Partner: p, Media: ms, Catalog: cat, Inventory: inv, Customers: cust, Tax: tx,
		Discounts: disc, Shipping: sh, Checkout: co, Payments: pay, Orders: ord, Couriers: cour, Invoices: invs, Features: feat, Account: acct, Engage: eng, OrderChanges: och, Upsell: ups, Bundles: bnd, Combined: cmb, Preorders: pre, Launchpad: lp, Marketplaces: mkp, Orgs: org, POS: posSvc, Flows: flowSvc, Loyalty: loy, Analytics: an, Marketing: mkt, GiftCards: gc, Downloads: dl, Apps: appSvc, StorefrontAPI: sfAPI, Controls: ctl, Themes: themes, ThemeGit: themeGit, ThemeStore: themeStore, AppStore: appStore, Content: cont, Domains: dom, Search: srch, Localize: loc}
}

// changePayer applies customers' paid order edits (specs-v2/60).
type changePayer struct{ o *orders.Service }

func (c changePayer) PayChange(ctx context.Context, tx db.TenantTx, id uuid.UUID, p payments.DraftPaid) (uuid.UUID, error) {
	return c.o.PayChangeIn(ctx, tx, id, orders.ChangePayment{Provider: p.Provider, Method: p.Method, Reference: p.Reference, Amount: p.Amount,
		AttemptID: p.AttemptID, Test: p.Test})
}

func (c changePayer) ChangePaymentFailed(ctx context.Context, tx db.TenantTx, id uuid.UUID) error {
	return c.o.ChangePaymentFailed(ctx, tx, id)
}

// draftPayer: a draft paid from its payment link becomes an order (12 → 13).
type draftPayer struct{ o *orders.Service }

func (d draftPayer) PayDraft(ctx context.Context, tx db.TenantTx, id uuid.UUID, p payments.DraftPaid) (uuid.UUID, error) {
	return d.o.PayDraftIn(ctx, tx, id, orders.DraftPayment{Provider: p.Provider, Method: p.Method, Status: p.Status, Amount: p.Amount,
		AttemptID: p.AttemptID, Reference: p.Reference, Test: p.Test})
}
