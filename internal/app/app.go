// Package app assembles the domain services shared by cmd/api and cmd/worker,
// so both processes wire modules (and their cross-module hooks) identically.
package app

import (
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/billing"
	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/checkout"
	"github.com/ecom-platform/ecom/internal/customers"
	"github.com/ecom-platform/ecom/internal/discounts"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/inventory"
	"github.com/ecom-platform/ecom/internal/media"
	"github.com/ecom-platform/ecom/internal/notify"
	"github.com/ecom-platform/ecom/internal/orders"
	"github.com/ecom-platform/ecom/internal/partner"
	"github.com/ecom-platform/ecom/internal/payments"
	"github.com/ecom-platform/ecom/internal/platform/crypto"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/storage"
	"github.com/ecom-platform/ecom/internal/shipping"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/tax"
	"github.com/ecom-platform/ecom/internal/tenancy"
	"github.com/ecom-platform/ecom/internal/theme"
)

// Config is shared by api and worker (env).
type Config struct {
	AdminURL string `env:"ADMIN_URL,required"`
	// STOREFRONT_DOMAIN: stores live at {handle}.{domain} (myecom.com).
	StorefrontDomain string `env:"STOREFRONT_DOMAIN,required"`
	// TRIAL_ALLOWS_LAUNCH lets trial stores remove their password (specs 06 §5).
	TrialAllowsLaunch bool `env:"TRIAL_ALLOWS_LAUNCH" envDefault:"false"`
	// STOREFRONT_PUBLIC_PORT: local only (Caddy listens on 8443).
	StorefrontPort string `env:"STOREFRONT_PUBLIC_PORT"`
	// GOTENBERG_URL renders PDFs (purchase orders, later invoices).
	GotenbergURL string `env:"GOTENBERG_URL"`
	// API_URL hosts inbound payment webhooks.
	APIURL string `env:"API_URL"`
}

type Deps struct {
	Platform *pgxpool.Pool // ecom_platform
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
	Billing   *billing.Service
	Authz     *authz.Service
	Notify    *notify.Service
	Stores    *store.Service
	Partner   *partner.Service
	Media     *media.Service
	Catalog   *catalog.Service
	Inventory *inventory.Service
	Customers *customers.Service
	Tax       *tax.Service
	Discounts *discounts.Service
	Shipping  *shipping.Service
	Checkout  *checkout.Service
	Payments  *payments.Service
	Orders    *orders.Service
	Themes    *theme.Service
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
	cat := catalog.NewService(d.Tenant, d.Platform, d.Jobs, d.Cache, ms, d.Log)
	bill.SetNotifier(n)
	n.SetStores(st)
	st.SetOrgs(p)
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
	pay := payments.NewService(payments.Config{StorefrontURL: st.StorefrontURL, APIURL: c.APIURL}, d.Tenant, d.Platform, d.Keyring, co, d.Resolver, d.Log)
	st.RegisterGuideCheck("setup_payments", pay.HasPaymentMethod)
	themes := theme.NewService(d.Tenant, d.Cache, d.Jobs, d.Log)
	st.RegisterStep(themes.ProvisioningStep())
	ord := orders.NewService(orders.Config{StorefrontURL: st.StorefrontURL, AdminURL: c.AdminURL}, d.Tenant, d.Jobs, cat, inv, cust, disc, tx, sh, n, co, d.Log)
	st.RegisterLaunchCheck("payments", pay.HasPaymentMethod)
	return &Services{Billing: bill, Authz: az, Notify: n, Stores: st, Partner: p, Media: ms, Catalog: cat, Inventory: inv, Customers: cust, Tax: tx,
		Discounts: disc, Shipping: sh, Checkout: co, Payments: pay, Orders: ord, Themes: themes}
}
