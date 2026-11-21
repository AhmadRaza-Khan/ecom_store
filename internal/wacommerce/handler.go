package wacommerce

import (
	"net/http"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the catalog settings under Settings › WhatsApp.
func (s *Service) StoreRoutes(rt *authz.Router) {
	d := authz.Decl{Permission: authz.SettingsNotifications}
	rt.Get("/whatsapp/catalog", d, s.httpGet)
	rt.Put("/whatsapp/catalog", d, s.httpSave)
	rt.Delete("/whatsapp/catalog", d, s.httpDisconnect)
	rt.Post("/whatsapp/catalog/sync", d, s.httpSync)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	st, err := s.Get(r.Context())
	respond(w, r, http.StatusOK, st, err)
}

func (s *Service) httpSave(w http.ResponseWriter, r *http.Request) {
	var in SettingsInput
	err := httpx.DecodeJSON(w, r, &in, 16<<10)
	var st Settings
	if err == nil {
		st, err = s.Save(r.Context(), in)
	}
	respond(w, r, http.StatusOK, st, err)
}

func (s *Service) httpDisconnect(w http.ResponseWriter, r *http.Request) {
	respond(w, r, 0, nil, s.Disconnect(r.Context()))
}

func (s *Service) httpSync(w http.ResponseWriter, r *http.Request) {
	respond(w, r, http.StatusAccepted, map[string]bool{"queued": true}, s.SyncNow(r.Context()))
}
