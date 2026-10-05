// Package adminapi assembles the Admin API (api.ecom.com). Every route is
// registered through an authz.Router with an access declaration; the coverage
// test fails if any mounted route lacks one (specs 03 §1).
package adminapi

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/media"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

const (
	Prefix      = "/admin/v1"
	StorePrefix = Prefix + "/stores/{store_id}"
)

type Deps struct {
	// Authenticate validates the bearer token and puts the oauth.Principal in
	// the context (oauth.Verifier.Authenticate in production).
	Authenticate func(scopes ...string) func(http.Handler) http.Handler
	Stores       *tenancy.Resolver
	Authz        *authz.Service
	Identity     *identity.Service
	Media        *media.Service
	Registry     *authz.Registry
	IPSource     httpx.ClientIPSource
	Log          *slog.Logger
}

func NewRouter(d Deps) chi.Router {
	r := chi.NewRouter()
	r.Use(authz.RequestActor(d.IPSource))
	r.Route(Prefix, func(r chi.Router) {
		r.Use(d.Authenticate("admin"))

		user := d.Registry.Router(r, Prefix, d.Identity, d.Log)
		user.Get("/me", authz.Decl{Authenticated: true}, me(d.Identity))
		d.Authz.UserRoutes(user)

		r.Route("/stores/{store_id}", func(r chi.Router) {
			r.Use(tenancy.AdminMiddleware(d.Stores, d.Authz), d.Authz.Load)
			store := d.Registry.Router(r, StorePrefix, d.Identity, d.Log)
			d.Authz.StoreRoutes(store)
			d.Media.StoreRoutes(store)
			// Later modules mount their store routes here.
		})
	})
	return r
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
