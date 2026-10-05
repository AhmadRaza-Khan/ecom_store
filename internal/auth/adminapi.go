package auth

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// MountAdminAPI mounts the identity endpoints of the Admin API (api.ecom.com).
// Store-scoped routes are added by later modules under /admin/v1/stores/{store_id}.
func MountAdminAPI(r chi.Router, v *oauth.Verifier, ids *identity.Service) {
	r.Route("/admin/v1", func(r chi.Router) {
		r.Use(v.Authenticate("admin"))
		r.Get("/me", func(w http.ResponseWriter, r *http.Request) {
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
		})
	})
}
