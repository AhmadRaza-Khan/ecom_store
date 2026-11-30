package flows

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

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

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return errs.Invalid("invalid_json", "The request body isn't valid JSON.")
	}
	return nil
}

func idParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

// StoreRoutes: the workflows admin.
func (s *Service) StoreRoutes(rt *authz.Router) {
	m := authz.Decl{Permission: authz.AutomationManage}
	rt.Get("/workflows", m, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.List(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Get("/workflows/catalog", m, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Catalog(r.Context())
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Post("/workflows", m, func(w http.ResponseWriter, r *http.Request) {
		var in Input
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Create(r.Context(), in)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Get("/workflows/{id}", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.Get(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	}))
	rt.Put("/workflows/{id}", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		var in Input
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Update(r.Context(), id, in)
		reply(w, r, http.StatusOK, out, err)
	}))
	rt.Delete("/workflows/{id}", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		reply(w, r, 0, nil, s.Delete(r.Context(), id))
	}))
	for _, st := range []string{"activate", "pause"} {
		status := map[string]string{"activate": "active", "pause": "paused"}[st]
		rt.Post("/workflows/{id}/"+st, m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
			out, err := s.SetStatus(r.Context(), id, status)
			reply(w, r, http.StatusOK, out, err)
		}))
	}
	run := func(test bool) http.HandlerFunc {
		return s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
			var in struct {
				Resource string      `json:"resource"`
				IDs      []uuid.UUID `json:"ids"`
			}
			if err := decode(r, &in); err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			out, err := s.RunOn(r.Context(), id, in.Resource, in.IDs, test)
			reply(w, r, http.StatusOK, map[string]any{"run_ids": out}, err)
		})
	}
	rt.Post("/workflows/{id}/test", m, run(true))
	rt.Post("/workflows/{id}/run", m, run(false))
	rt.Get("/workflows/{id}/runs", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := s.Runs(r.Context(), id, r.URL.Query().Get("status"), limit)
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	}))
	rt.Get("/workflow-runs/{id}", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.RunDetail(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	}))
	rt.Post("/workflow-runs/{id}/cancel", m, s.withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		reply(w, r, 0, nil, s.CancelRun(r.Context(), id))
	}))
}

func (s *Service) withID(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		fn(w, r, id)
	}
}
