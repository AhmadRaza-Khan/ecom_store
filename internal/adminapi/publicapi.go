package adminapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/app"
	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// mountPublicAPI mounts the public Admin API (specs 30): the store routes a
// version exposes, guarded by app tokens and scopes, plus the routes only
// apps have, the OpenAPI document and the partner code exchange.
func mountPublicAPI(r chi.Router, d Deps) {
	r.Route("/admin/oauth", func(r chi.Router) {
		pub := d.Registry.Router(r, "/admin/oauth", d.Identity, d.Log)
		pub.Post("/access_token", authz.Decl{Public: true, NoAudit: true, Why: "audited in the store when the token is issued"}, d.Apps.HTTPAccessToken)
	})
	r.Route(APIPrefix, func(r chi.Router) {
		r.NotFound(notFoundJSON)
		r.MethodNotAllowed(notFoundJSON)
		pub := d.Registry.Router(r, APIPrefix, d.Identity, d.Log)
		pub.Get("/openapi.json", authz.Decl{Public: true}, d.Apps.OpenAPIHandler(d.Registry, APIPrefix))
		r.Group(func(r chi.Router) {
			r.Use(d.Apps.Middleware)
			publicRoutes(r, d, d.Registry)
			if d.Tenant != nil {
				graphqlRoutes(d.Registry.Router(r, APIPrefix, d.Identity, d.Log), d) // specs-v2/56
			}
		})
	})
}

func publicRoutes(r chi.Router, d Deps, reg *authz.Registry) {
	storeRoutes(reg.FilteredRouter(r, APIPrefix, d.Identity, d.Log, d.Apps.RouteFilter()), d)
	d.Apps.AppRoutes(reg.Router(r, APIPrefix, d.Identity, d.Log))
}

func notFoundJSON(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, errs.NotFound("not_found", "No such endpoint in this API version. See openapi.json for the ones there are."))
}

// PublicCall runs a public Admin API route in-process as the caller in the
// context (GraphQL mutations): same validation, audit, events. A POST gets
// an idempotency key of its own.
func PublicCall(d Deps) func(ctx context.Context, method, path string, body any) (int, []byte, error) {
	h := chi.NewRouter()
	h.Route(APIPrefix, func(r chi.Router) {
		publicRoutes(r, d, authz.NewRegistry())
	})
	return func(ctx context.Context, method, path string, body any) (int, []byte, error) {
		var rd io.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				return 0, nil, err
			}
			rd = bytes.NewReader(b)
		}
		version := apps.CurrentVersion
		if c, ok := apps.CallerFrom(ctx); ok && c.APIVersion != "" {
			version = c.APIVersion
		}
		// A fresh route context: the caller's (the GraphQL request's) isn't this route's.
		ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
		req, err := http.NewRequestWithContext(ctx, method, "/admin/api/"+version+"/"+strings.TrimPrefix(path, "/"), rd)
		if err != nil {
			return 0, nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if method == http.MethodPost {
			req.Header.Set("Idempotency-Key", uuid.NewString())
		}
		rec := &recorder{header: http.Header{}, status: http.StatusOK}
		h.ServeHTTP(rec, req)
		return rec.status, rec.body.Bytes(), nil
	}
}

// PublicResources reads public API resources in-process (webhook payloads,
// bulk exports) as the caller in the context, without HTTP or a token.
func PublicResources(d Deps) apps.ResourceFetcher {
	h := chi.NewRouter()
	h.Route(APIPrefix, func(r chi.Router) {
		publicRoutes(r, d, authz.NewRegistry())
	})
	return func(ctx context.Context, eff authz.Effective, path string) (int, []byte, error) {
		ctx = authz.WithEffective(ctx, eff)
		if a := audit.ActorFrom(ctx); a.Type == "system" && a.Name == "" {
			ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: eff.ActorName})
		}
		version := apps.CurrentVersion
		if c, ok := apps.CallerFrom(ctx); ok && c.APIVersion != "" {
			version = c.APIVersion
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/admin/api/"+version+"/"+strings.TrimPrefix(path, "/"), nil)
		if err != nil {
			return 0, nil, err
		}
		rec := &recorder{header: http.Header{}, status: http.StatusOK}
		h.ServeHTTP(rec, req)
		return rec.status, rec.body.Bytes(), nil
	}
}

type recorder struct {
	header http.Header
	body   bytes.Buffer
	status int
	wrote  bool
}

func (r *recorder) Header() http.Header { return r.header }
func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}
func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.body.Write(b)
}

// ServiceDeps fills the module services from the app's (worker, tools).
func ServiceDeps(svc *app.Services) Deps {
	return Deps{Authz: svc.Authz, Media: svc.Media, Catalog: svc.Catalog, Inventory: svc.Inventory, Customers: svc.Customers, Tax: svc.Tax,
		Discounts: svc.Discounts, Shipping: svc.Shipping, Checkout: svc.Checkout, Payments: svc.Payments, Orders: svc.Orders, Couriers: svc.Couriers,
		Invoices: svc.Invoices, Features: svc.Features, Engage: svc.Engage, Upsell: svc.Upsell, Bundles: svc.Bundles, Combined: svc.Combined, Preorders: svc.Preorders, Launchpad: svc.Launchpad, Marketplaces: svc.Marketplaces, Orgs: svc.Orgs, POS: svc.POS, Flows: svc.Flows, Loyalty: svc.Loyalty, Analytics: svc.Analytics, Marketing: svc.Marketing, GiftCards: svc.GiftCards, Downloads: svc.Downloads,
		Apps: svc.Apps, Controls: svc.Controls, Themes: svc.Themes, ThemeGit: svc.ThemeGit, ThemeStore: svc.ThemeStore, AppStore: svc.AppStore, Content: svc.Content, Domains: svc.Domains, Search: svc.Search, Localize: svc.Localize, Billing: svc.Billing,
		Notify: svc.Notify, Store: svc.Stores, Partner: svc.Partner, Sample: svc.Sample, Tenant: svc.Tenant, Cache: svc.Cache}
}
