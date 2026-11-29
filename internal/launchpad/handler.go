package launchpad

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes: the launchpad and scheduled theme publishing.
func (s *Service) StoreRoutes(rt *authz.Router, storefrontURL func(handle string) string) {
	m := authz.Decl{Permission: authz.LaunchpadManage}
	rt.Get("/launch-events", m, s.httpList)
	rt.Post("/launch-events", m, s.httpCreate)
	rt.Get("/launch-events/{id}", m, s.httpGet)
	rt.Put("/launch-events/{id}", m, s.httpUpdate)
	rt.Delete("/launch-events/{id}", m, s.httpDelete)
	rt.Post("/launch-events/{id}/check", authz.Decl{Permission: authz.LaunchpadManage, NoAudit: true, Why: "a dry run that changes nothing"},
		s.action(s.Check))
	rt.Post("/launch-events/{id}/schedule", m, s.action(s.Schedule))
	rt.Post("/launch-events/{id}/unschedule", m, s.action(s.Unschedule))
	rt.Post("/launch-events/{id}/start", m, s.action(s.StartNow))
	rt.Post("/launch-events/{id}/end", m, s.action(s.EndNow))
	rt.Post("/launch-events/{id}/retry", m, s.action(s.Retry))
	rt.Post("/launch-events/{id}/actions/{action_id}/skip", m, s.httpSkip)
	rt.Post("/launch-events/{id}/preview", authz.Decl{Permission: authz.LaunchpadManage, NoAudit: true, Why: "issues a read-only preview link"},
		func(w http.ResponseWriter, r *http.Request) {
			id, err := idParam(r, "id")
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			p, err := s.CreatePreview(r.Context(), id, storefrontURL(current(r.Context()).Handle))
			reply(w, r, http.StatusOK, p, err)
		})
	rt.Get("/theme-schedules", authz.Decl{Permission: authz.ThemesView}, s.httpThemeSchedules)
	rt.Post("/theme-schedules", authz.Decl{Permission: authz.ThemesPublish}, s.httpScheduleTheme)
	rt.Delete("/theme-schedules/{id}", authz.Decl{Permission: authz.ThemesPublish}, s.httpCancelThemeSchedule)
}

func idParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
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

func (s *Service) action(fn func(ctx context.Context, id uuid.UUID) (Event, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := fn(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	}
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	list, err := s.Events(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	s.action(s.Event)(w, r)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	var in EventInput
	if err := httpx.DecodeJSON(w, r, &in, 4<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.CreateEvent(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in EventInput
	if err := httpx.DecodeJSON(w, r, &in, 4<<20); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.UpdateEvent(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	reply(w, r, 0, nil, s.DeleteEvent(r.Context(), id))
}

func (s *Service) httpSkip(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	actionID, err := idParam(r, "action_id")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Skip(r.Context(), id, actionID)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpThemeSchedules(w http.ResponseWriter, r *http.Request) {
	list, err := s.ThemeSchedules(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpScheduleTheme(w http.ResponseWriter, r *http.Request) {
	var in ThemeScheduleInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.ScheduleTheme(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpCancelThemeSchedule(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r, "id")
	if err != nil {
		httpx.WriteError(w, r, ErrScheduleFound)
		return
	}
	reply(w, r, 0, nil, s.CancelThemeSchedule(r.Context(), id))
}
