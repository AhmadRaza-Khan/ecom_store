package adminapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// cliDeviceRoutes: /me/cli-devices, the signed-in user's CLI sessions
// (specs-v2/47).
func cliDeviceRoutes(rt *authz.Router, s *oauth.Server) {
	own := authz.Decl{Authenticated: true, NoAudit: true, Why: "the user's own CLI devices: audited in the platform log"}
	reply := func(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
		switch {
		case err != nil:
			httpx.WriteError(w, r, err)
		case v == nil:
			w.WriteHeader(status)
		default:
			httpx.WriteJSON(w, status, v)
		}
	}
	rt.Get("/me/cli-devices", own, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.CLIDevices(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Post("/me/cli-devices", own, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		d, err := s.RegisterCLIDevice(r.Context(), in.Name)
		reply(w, r, http.StatusCreated, d, err)
	})
	rt.Put("/me/cli-devices/{id}", own, func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err == nil {
			err = s.TouchCLIDevice(r.Context(), id)
		}
		reply(w, r, http.StatusNoContent, nil, err)
	})
	rt.Delete("/me/cli-devices/{id}", own, func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err == nil {
			err = s.SignOutCLIDevice(r.Context(), id)
		}
		reply(w, r, http.StatusNoContent, nil, err)
	})
}
