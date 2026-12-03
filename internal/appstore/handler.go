package appstore

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the Apps section. Every member sees the apps (the
// sidebar shows an app's pages only while it's installed). Installing and
// uninstalling need the permission of what the app changes, so each kind
// has its own routes: settings.general for features, settings.payments
// (with its recent second factor) for payment providers, settings.shipping
// for couriers. Audited in the services.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/app-store/apps", authz.Decl{AnyMember: true}, s.httpList)
	rt.Get("/app-store/apps/{key}", authz.Decl{AnyMember: true}, s.httpGet)
	for _, k := range []struct {
		kind string
		perm authz.Permission
	}{{KindFeature, authz.SettingsGeneral}, {KindPayment, authz.SettingsPayments}, {KindCourier, authz.SettingsShipping}} {
		kind, perm := k.kind, k.perm
		rt.Post("/app-store/"+kind+"s/{key}/install", authz.Decl{Permission: perm}, s.httpSet(kind, true))
		rt.Post("/app-store/"+kind+"s/{key}/uninstall", authz.Decl{Permission: perm}, s.httpSet(kind, false))
	}
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	out, err := s.List(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	out, err := s.Get(r.Context(), chi.URLParam(r, "key"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpSet(kind string, installed bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := s.set(r.Context(), kind, chi.URLParam(r, "key"), installed)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}
