package wacommerce

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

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

	view, manage := authz.Decl{Permission: authz.MarketingView}, authz.Decl{Permission: authz.MarketingManage}
	rt.Get("/whatsapp/broadcasts", view, s.httpBroadcasts)
	rt.Post("/whatsapp/broadcasts", manage, s.httpCreateBroadcast)
	rt.Get("/whatsapp/broadcasts/audience", view, s.httpAudience)
	rt.Get("/whatsapp/broadcasts/{id}", view, s.httpBroadcast)
	rt.Put("/whatsapp/broadcasts/{id}", manage, s.httpUpdateBroadcast)
	rt.Delete("/whatsapp/broadcasts/{id}", manage, s.httpDeleteBroadcast)
	rt.Post("/whatsapp/broadcasts/{id}/submit", manage, s.httpSubmitBroadcast)
	rt.Post("/whatsapp/broadcasts/{id}/schedule", manage, s.httpScheduleBroadcast)
	rt.Post("/whatsapp/broadcasts/{id}/cancel", manage, s.httpCancelBroadcast)
	rt.Get("/whatsapp/report", authz.Decl{Permission: authz.AnalyticsView}, s.httpReport)
}

func (s *Service) httpReport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	to := time.Now()
	from := to.AddDate(0, 0, -29)
	if v, err := time.Parse(time.DateOnly, q.Get("from")); err == nil {
		from = v
	}
	if v, err := time.Parse(time.DateOnly, q.Get("to")); err == nil {
		to = v
	}
	rep, err := s.Report(r.Context(), from, to)
	respond(w, r, http.StatusOK, rep, err)
}

func pathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, ErrBroadcastNotFound)
		return id, false
	}
	return id, true
}

func (s *Service) httpBroadcasts(w http.ResponseWriter, r *http.Request) {
	list, err := s.Broadcasts(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpBroadcast(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	b, err := s.Broadcast(r.Context(), id)
	respond(w, r, http.StatusOK, b, err)
}

func (s *Service) httpCreateBroadcast(w http.ResponseWriter, r *http.Request) {
	var in BroadcastInput
	err := httpx.DecodeJSON(w, r, &in, 32<<10)
	var b Broadcast
	if err == nil {
		b, err = s.CreateBroadcast(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, b, err)
}

func (s *Service) httpUpdateBroadcast(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in BroadcastInput
	err := httpx.DecodeJSON(w, r, &in, 32<<10)
	var b Broadcast
	if err == nil {
		b, err = s.UpdateBroadcast(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, b, err)
}

func (s *Service) httpDeleteBroadcast(w http.ResponseWriter, r *http.Request) {
	if id, ok := pathID(w, r); ok {
		respond(w, r, 0, nil, s.DeleteBroadcast(r.Context(), id))
	}
}

func (s *Service) httpSubmitBroadcast(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	b, err := s.SubmitBroadcast(r.Context(), id)
	respond(w, r, http.StatusOK, b, err)
}

func (s *Service) httpScheduleBroadcast(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in struct {
		ScheduledAt *time.Time `json:"scheduled_at"`
		Version     int        `json:"version"`
	}
	err := httpx.DecodeJSON(w, r, &in, 4<<10)
	var b Broadcast
	if err == nil {
		b, err = s.ScheduleBroadcast(r.Context(), id, in.ScheduledAt, in.Version)
	}
	respond(w, r, http.StatusOK, b, err)
}

func (s *Service) httpCancelBroadcast(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	b, err := s.CancelBroadcast(r.Context(), id)
	respond(w, r, http.StatusOK, b, err)
}

func (s *Service) httpAudience(w http.ResponseWriter, r *http.Request) {
	var seg *uuid.UUID
	if v := r.URL.Query().Get("segment_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.WriteError(w, r, fieldErr("segment_id", "invalid", "Unknown segment."))
			return
		}
		seg = &id
	}
	days, _ := strconv.Atoi(r.URL.Query().Get("exclude_recent_days"))
	a, err := s.AudienceSize(r.Context(), seg, max(0, min(days, 365)))
	respond(w, r, http.StatusOK, a, err)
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
