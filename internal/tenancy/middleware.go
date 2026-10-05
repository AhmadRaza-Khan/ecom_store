package tenancy

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// StorefrontMiddleware resolves the store from the Host header. Unknown hosts and
// stores that are provisioning or closed get 404; paused and frozen stores pass
// through so the renderer can show the opening-soon / password page.
func StorefrontMiddleware(res *Resolver) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sc, err := res.ByHost(r.Context(), r.Host)
			if err == nil && sc.StorefrontMode() == StorefrontUnavailable {
				err = ErrStoreNotFound
			}
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), sc)))
		})
	}
}

// MembershipChecker reports whether the authenticated actor in ctx may access
// the store (staff membership, collaborator access or API token scope).
// Implemented by the partner/authz modules.
type MembershipChecker interface {
	CanAccessStore(ctx context.Context, storeID uuid.UUID) (bool, error)
}

// AdminMiddleware resolves the store from the {store_id} URL parameter and checks
// the actor's membership. Unknown store and no access both return 404 so store
// ids cannot be probed. Closed stores are not reachable through the admin.
func AdminMiddleware(res *Resolver, members MembershipChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(chi.URLParam(r, "store_id"))
			if err != nil {
				httpx.WriteError(w, r, ErrStoreNotFound)
				return
			}
			sc, err := res.ByID(r.Context(), id)
			if err == nil && sc.AdminAccess() == AdminNone {
				err = ErrStoreNotFound
			}
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			ok, err := members.CanAccessStore(r.Context(), id)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			if !ok {
				httpx.WriteError(w, r, ErrStoreNotFound)
				return
			}
			next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), sc)))
		})
	}
}
