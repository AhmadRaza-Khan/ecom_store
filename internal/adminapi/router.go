// Package adminapi assembles the Admin API (api.sooquna.com). Every route is
// registered through an authz.Router with an access declaration; the coverage
// test fails if any mounted route lacks one (specs 03 §1).
package adminapi

import (
	"log/slog"
	"net/http"

	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/platform/db"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/ai"
	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/appstore"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/bundles"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/combined"
	"github.com/sooquna/sooquna/internal/content"
	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/couriers"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/docsfeedback"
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
	"github.com/sooquna/sooquna/internal/leads"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/loyalty"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/marketplaces"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/orgs"
	"github.com/sooquna/sooquna/internal/partner"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/pos"
	"github.com/sooquna/sooquna/internal/preorders"
	"github.com/sooquna/sooquna/internal/sample"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/shipping"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/storeexport"
	"github.com/sooquna/sooquna/internal/support"
	"github.com/sooquna/sooquna/internal/tax"
	"github.com/sooquna/sooquna/internal/tenancy"
	"github.com/sooquna/sooquna/internal/theme"
	"github.com/sooquna/sooquna/internal/themegit"
	"github.com/sooquna/sooquna/internal/themestore"
	"github.com/sooquna/sooquna/internal/upsell"
	"github.com/sooquna/sooquna/internal/wacommerce"
)

const (
	PublicPrefix = "/public/v1"
	POSPrefix    = "/pos/v1"
	Prefix       = "/admin/v1"
	StorePrefix  = Prefix + "/stores/{store_id}"
	// APIPrefix is the public, versioned Admin API (specs 30).
	APIPrefix = "/admin/api/{version}"
)

type Deps struct {
	Leads *leads.Service // the marketing site's contact form (04); nil: not mounted
	// Support is "Contact support" in the admin's help panel (V2 59); nil: not mounted
	Support *support.Service
	// DocsFeedback counts "Was this page helpful?" on sooquna.com/docs (33)
	// and /help, and help searches with no result (V2 59); nil: not mounted
	DocsFeedback *docsfeedback.Service
	// Authenticate validates the bearer token and puts the oauth.Principal in
	// the context (oauth.Verifier.Authenticate in production).
	Authenticate func(scopes ...string) func(http.Handler) http.Handler
	Stores       *tenancy.Resolver
	Authz        *authz.Service
	Identity     *identity.Service
	Media        *media.Service
	Catalog      *catalog.Service
	Inventory    *inventory.Service
	Customers    *customers.Service
	Tax          *tax.Service
	Discounts    *discounts.Service
	Shipping     *shipping.Service
	Checkout     *checkout.Service
	Payments     *payments.Service
	Couriers     *couriers.Service
	Invoices     *invoices.Service
	Features     *features.Service
	Engage       *engage.Service
	Upsell       *upsell.Service
	Bundles      *bundles.Service
	Combined     *combined.Service
	Preorders    *preorders.Service
	Launchpad    *launchpad.Service
	Marketplaces *marketplaces.Service
	Orgs         *orgs.Service
	POS          *pos.Service
	Flows        *flows.Service
	Loyalty      *loyalty.Service
	Analytics    *analytics.Service
	Marketing    *marketing.Service
	GiftCards    *giftcards.Service
	Downloads    *downloads.Service
	Apps         *apps.Service
	Controls     *controls.Service
	Sample       *sample.Service
	StoreExport  *storeexport.Service // nil: not mounted
	Orders       *orders.Service
	Themes       *theme.Service
	ThemeGit     *themegit.Service   // GitHub sync (specs-v2/47); nil = not wired
	ThemeStore   *themestore.Service // the theme store (specs-v2/47); nil = not wired
	AppStore     *appstore.Service   // Sooquna's apps (specs-v2/43); nil = not wired
	Content      *content.Service
	Domains      *domains.Service
	Search       *search.Service
	Localize     *localize.Service
	AI           *ai.Service // AI Builder; nil: not mounted
	Billing      *billing.Service
	Notify       *notify.Service
	Inbox        *inbox.Service      // WhatsApp inbox (specs-v2/58); nil: not mounted
	WACommerce   *wacommerce.Service // WhatsApp catalog (specs-v2/58 e); nil: not mounted
	Store        *store.Service
	Partner      *partner.Service
	Shell        *shell.Service
	Registry     *authz.Registry
	IPSource     httpx.ClientIPSource
	Log          *slog.Logger
	// OAuth is the authorization server (CLI devices, specs-v2/47); nil: not mounted.
	OAuth *oauth.Server
	// The tenant database and cache (GraphQL, specs-v2/56).
	Tenant *db.TenantDB
	Cache  redis.Cmdable
}

func NewRouter(d Deps) chi.Router {
	r := chi.NewRouter()
	r.Use(authz.RequestActor(d.IPSource))
	if d.POS != nil {
		// The point of sale's API (specs-v2/39): a registered device, and its
		// signed-in staff member.
		r.Route(POSPrefix, func(r chi.Router) {
			d.POS.DeviceRoutes(d.Registry.Router(r, POSPrefix, d.Identity, d.Log))
			r.Group(func(r chi.Router) {
				r.Use(d.POS.Middleware)
				d.POS.TillRoutes(d.Registry.Router(r, POSPrefix, d.Identity, d.Log))
			})
		})
	}
	r.Route(PublicPrefix, func(r chi.Router) {
		public := d.Registry.Router(r, PublicPrefix, d.Identity, d.Log)
		public.Get("/plans", authz.Decl{Public: true}, d.Billing.PublicPlansHandler)
		public.Get("/app/version", authz.Decl{Public: true}, d.Notify.AppVersionHandler) // the merchant app's forced updates
		if d.Marketplaces != nil {
			d.Marketplaces.PublicRoutes(public) // Amazon's authorization callback (specs-v2/62)
		}
		if d.ThemeGit != nil {
			d.ThemeGit.PublicRoutes(public) // GitHub's callback and webhooks (specs-v2/47)
		}
		d.Apps.PublicRoutes(public) // App Store listing images and the public list (specs-v2/43)
		if d.ThemeStore != nil {
			d.ThemeStore.PublicRoutes(public) // the theme store on the marketing site (specs-v2/47)
		}
		if d.Leads != nil {
			public.Post("/leads", authz.Decl{Public: true, NoAudit: true,
				Why: "marketing contact form: emails sales, changes no account or store"}, d.Leads.Handler)
		}
		if d.DocsFeedback != nil {
			public.Post("/docs-feedback", authz.Decl{Public: true, NoAudit: true,
				Why: "docs page votes: anonymous counters, changes no account or store"}, d.DocsFeedback.Handler)
			public.Post("/help-searches", authz.Decl{Public: true, NoAudit: true,
				Why: "help searches with no result: anonymous counters, changes no account or store"}, d.DocsFeedback.MissHandler)
		}
	})
	if d.Apps != nil {
		mountPublicAPI(r, d)
	}
	r.Route(Prefix, func(r chi.Router) {
		r.Group(func(r chi.Router) { // ticket-authenticated SSE stream
			d.Shell.PublicRoutes(d.Registry.Router(r, Prefix, d.Identity, d.Log))
		})
		if d.AI != nil {
			r.Group(func(r chi.Router) { // the AI job stream, also ticket-authenticated
				d.AI.PublicRoutes(d.Registry.Router(r, Prefix, d.Identity, d.Log))
			})
		}
		r.Group(func(r chi.Router) {
			r.Use(d.Authenticate("admin"))
			if d.Controls != nil {
				r.Use(d.Controls.AdminMiddleware) // maintenance pauses changes (31)
			}
			authenticated(r, d)
		})
	})
	return r
}

func authenticated(r chi.Router, d Deps) {
	user := d.Registry.Router(r, Prefix, d.Identity, d.Log)
	user.Get("/me", authz.Decl{Authenticated: true}, me(d.Identity))
	user.Get("/me/step-up", authz.Decl{Authenticated: true}, stepUp(d.Identity))
	if d.OAuth != nil {
		cliDeviceRoutes(user, d.OAuth)
	}
	d.Authz.UserRoutes(user)
	d.Store.UserRoutes(user)
	d.Partner.UserRoutes(user, d.IPSource)
	if d.Orgs != nil {
		d.Orgs.UserRoutes(user) // the organization admin (specs-v2/65)
	}

	r.Route("/stores/{store_id}", func(r chi.Router) {
		r.Use(tenancy.AdminMiddleware(d.Stores, d.Authz), d.Authz.Load)
		store := d.Registry.Router(r, StorePrefix, d.Identity, d.Log)
		storeRoutes(store, d)
		if d.Apps != nil && d.Tenant != nil {
			explorerRoutes(store, d) // the admin's GraphQL explorer (specs-v2/56)
		}
	})
	if d.Apps != nil {
		d.Apps.UserRoutes(user)
	}
	if d.ThemeStore != nil {
		d.ThemeStore.UserRoutes(user) // partners' themes (specs-v2/47)
	}
}

// storeRoutes mounts every module's store routes: on the internal admin API,
// and (filtered) on the public Admin API.
func storeRoutes(store *authz.Router, d Deps) {
	d.Authz.StoreRoutes(store)
	d.Media.StoreRoutes(store)
	d.Store.StoreRoutes(store)
	d.Notify.StoreRoutes(store)
	if d.Support != nil {
		d.Support.StoreRoutes(store)
	}
	if d.Inbox != nil {
		d.Inbox.StoreRoutes(store)
	}
	if d.WACommerce != nil {
		d.WACommerce.StoreRoutes(store)
	}
	d.Partner.StoreRoutes(store)
	d.Billing.StoreRoutes(store)
	if d.Shell != nil {
		d.Shell.StoreRoutes(store)
	}
	d.Catalog.StoreRoutes(store)
	d.Inventory.StoreRoutes(store)
	d.Customers.StoreRoutes(store)
	d.Tax.StoreRoutes(store)
	d.Discounts.StoreRoutes(store)
	d.Shipping.StoreRoutes(store)
	d.Checkout.StoreRoutes(store)
	d.Payments.StoreRoutes(store)
	d.Orders.StoreRoutes(store)
	if d.Couriers != nil {
		d.Couriers.StoreRoutes(store)
	}
	if d.Invoices != nil {
		d.Invoices.StoreRoutes(store)
	}
	d.Themes.StoreRoutes(store, d.Store.StorefrontURL)
	if d.ThemeStore != nil {
		d.ThemeStore.StoreRoutes(store)
	}
	if d.ThemeGit != nil {
		d.ThemeGit.StoreRoutes(store)
	}
	d.Content.StoreRoutes(store)
	d.Domains.StoreRoutes(store)
	d.Search.StoreRoutes(store)
	d.Localize.StoreRoutes(store)
	if d.Features != nil {
		d.Features.StoreRoutes(store)
	}
	if d.AppStore != nil {
		d.AppStore.StoreRoutes(store)
	}
	if d.Engage != nil {
		d.Engage.StoreRoutes(store)
	}
	if d.Upsell != nil {
		d.Upsell.StoreRoutes(store)
	}
	if d.Bundles != nil {
		d.Bundles.StoreRoutes(store)
	}
	if d.Combined != nil {
		d.Combined.StoreRoutes(store) // combined listings (specs-v2/64)
	}
	if d.Launchpad != nil {
		d.Launchpad.StoreRoutes(store, d.Store.StorefrontURL)
	}
	if d.Marketplaces != nil {
		d.Marketplaces.StoreRoutes(store)
	}
	if d.POS != nil {
		d.POS.StoreRoutes(store) // devices, PINs, receipts, shift reports (specs-v2/39)
	}
	if d.Flows != nil {
		d.Flows.StoreRoutes(store) // workflows (specs-v2/55)
	}
	if d.Loyalty != nil {
		d.Loyalty.StoreRoutes(store) // rewards program (specs-v2/50)
	}
	if d.Preorders != nil {
		d.Preorders.StoreRoutes(store)
	}
	if d.Marketing != nil {
		d.Marketing.StoreRoutes(store)
	}
	if d.GiftCards != nil {
		d.GiftCards.StoreRoutes(store)
		if d.Downloads != nil {
			d.Downloads.StoreRoutes(store)
		}
	}
	if d.Analytics != nil {
		d.Analytics.StoreRoutes(store)
	}
	if d.Apps != nil {
		d.Apps.StoreRoutes(store)
	}
	if d.Sample != nil {
		d.Sample.StoreRoutes(store)
	}
	if d.StoreExport != nil {
		d.StoreExport.StoreRoutes(store)
	}
	if d.Controls != nil {
		d.Controls.StoreRoutes(store)
	}
	if d.AI != nil {
		d.AI.StoreRoutes(store)
	}
	// Later modules mount their store routes here.
}

// stepUp reports how long the recent second-factor sign-in stays valid
// (step_up_required / mfa_required when there is none).
func stepUp(ids *identity.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		left, err := authz.StepUpValidFor(r.Context(), ids)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"valid_for": int(left.Seconds())})
	}
}

func me(ids *identity.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := oauth.PrincipalFrom(r.Context())
		u, err := ids.UserByID(r.Context(), p.UserID)
		if err != nil {
			httpx.WriteError(w, r, errs.Unauthenticated("invalid_token", "The access token is invalid or expired."))
			return
		}
		mfa, err := ids.MFAEnabled(r.Context(), u.ID)
		if err != nil {
			httpx.WriteError(w, r, errs.Internal(err))
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"id": u.ID, "email": u.Email, "email_verified": u.EmailVerifiedAt != nil, "name": u.Name,
			"locale": u.Locale, "timezone": u.Timezone, "mfa_enabled": mfa,
			"session": map[string]any{"id": p.SessionID, "auth_time": p.AuthTime, "amr": p.AMR},
		})
	}
}
