package features

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts Settings > Store features. Every member may see which
// features are on (the theme editor and other pages need it); switching
// them is settings.general (store managers can; no step-up like apps).
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/features", authz.Decl{AnyMember: true}, s.httpList)
	rt.Get("/features/{key}", authz.Decl{AnyMember: true}, s.httpGet)
	rt.Put("/features/{key}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdate)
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

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	var in UpdateInput
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Update(r.Context(), chi.URLParam(r, "key"), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
