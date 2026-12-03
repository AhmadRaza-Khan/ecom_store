package themegit

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	switch {
	case err != nil:
		httpx.WriteError(w, r, err)
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		httpx.WriteJSON(w, status, v)
	}
}

var errBadID = errs.NotFound("not_found", "Not found.")

func themeID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, errBadID
	}
	return id, nil
}

func installationID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "iid"), 10, 64)
	if err != nil {
		return 0, errBadID
	}
	return id, nil
}

// StoreRoutes: GitHub accounts, repositories and theme connections.
func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.ThemesView}
	publish := authz.Decl{Permission: authz.ThemesPublish}
	rt.Get("/github", view, func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Status(r.Context())
		reply(w, r, http.StatusOK, st, err)
	})
	rt.Post("/github/link", authz.Decl{Permission: authz.ThemesPublish, NoAudit: true,
		Why: "only starts the GitHub sign-in; linking is audited when GitHub confirms it"},
		func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Mode string `json:"mode"` // install | authorize
			}
			if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			u, err := s.Link(r.Context(), in.Mode)
			reply(w, r, http.StatusOK, map[string]string{"url": u}, err)
		})
	rt.Delete("/github/installations/{iid}", publish, func(w http.ResponseWriter, r *http.Request) {
		id, err := installationID(r)
		if err == nil {
			err = s.Unlink(r.Context(), id)
		}
		reply(w, r, http.StatusNoContent, nil, err)
	})
	rt.Get("/github/installations/{iid}/repositories", publish, func(w http.ResponseWriter, r *http.Request) {
		id, err := installationID(r)
		var out []Repo
		if err == nil {
			out, err = s.Repos(r.Context(), id)
		}
		reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/github/installations/{iid}/branches", publish, func(w http.ResponseWriter, r *http.Request) {
		id, err := installationID(r)
		var out []string
		if err == nil {
			out, err = s.Branches(r.Context(), id, r.URL.Query().Get("repo"))
		}
		reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/github/connections", view, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Connections(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Post("/github/connections", publish, func(w http.ResponseWriter, r *http.Request) {
		var in ConnectInput
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		c, err := s.Connect(r.Context(), in)
		reply(w, r, http.StatusCreated, c, err)
	})
	rt.Get("/themes/{id}/github", view, func(w http.ResponseWriter, r *http.Request) {
		id, err := themeID(r)
		var c Connection
		if err == nil {
			c, err = s.ForTheme(r.Context(), id)
		}
		reply(w, r, http.StatusOK, c, err)
	})
	rt.Delete("/themes/{id}/github", publish, func(w http.ResponseWriter, r *http.Request) {
		id, err := themeID(r)
		if err == nil {
			err = s.Disconnect(r.Context(), id)
		}
		reply(w, r, http.StatusNoContent, nil, err)
	})
	rt.Post("/themes/{id}/github/sync", authz.Decl{Permission: authz.ThemesEditCode}, func(w http.ResponseWriter, r *http.Request) {
		id, err := themeID(r)
		if err == nil {
			err = s.SyncNow(r.Context(), id)
		}
		reply(w, r, http.StatusAccepted, map[string]bool{"queued": true}, err)
	})
}

// PublicRoutes: where GitHub sends staff back after installing or
// authorizing the App, and its webhooks.
func (s *Service) PublicRoutes(rt *authz.Router) {
	rt.Get("/github/callback", authz.Decl{Public: true, NoAudit: true, Why: "audited in the store when installations are linked"},
		func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			to, err := s.Callback(r.Context(), q.Get("state"), q.Get("code"), q.Get("installation_id"))
			if err != nil {
				s.log.WarnContext(r.Context(), "github callback", "error", err)
			}
			if to == "" {
				httpx.WriteError(w, r, err)
				return
			}
			http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // our admin's address
		})
	rt.Post("/github/webhook", authz.Decl{Public: true, NoAudit: true, Why: "GitHub's signed events: syncs they start are audited in the store"},
		func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 25<<20))
			if err != nil {
				httpx.WriteError(w, r, errs.Invalid("too_large", "Payload too large."))
				return
			}
			err = s.Webhook(r.Context(), r.Header.Get("X-GitHub-Event"), body, r.Header.Get("X-Hub-Signature-256"))
			if errors.Is(err, ErrSignature) {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
}
