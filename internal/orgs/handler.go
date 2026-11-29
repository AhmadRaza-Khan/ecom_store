package orgs

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

const orgAudited = "org admin: written to the org audit log (and store audit logs for store changes)"

// UserRoutes: the organization admin (/orgs/{org}/…), for signed-in members.
func (s *Service) UserRoutes(rt *authz.Router) {
	read := authz.Decl{Authenticated: true}
	write := authz.Decl{Authenticated: true, NoAudit: true, Why: orgAudited}
	rt.Get("/orgs/{org}", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) { return s.Settings(r.Context(), a, org) }))
	rt.Put("/orgs/{org}/settings", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		var in SettingsInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.UpdateSettings(r.Context(), a, org, in)
	}))
	rt.Get("/orgs/{org}/overview", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		return s.Overview(r.Context(), a, org, days)
	}))
	rt.Get("/orgs/{org}/roles", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		list, err := s.Roles(r.Context(), a, org)
		return map[string]any{"data": list}, err
	}))
	rt.Post("/orgs/{org}/roles", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		var in RoleInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.SaveRole(r.Context(), a, org, nil, in)
	}))
	rt.Put("/orgs/{org}/roles/{id}", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		var in RoleInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.SaveRole(r.Context(), a, org, &id, in)
	}))
	rt.Delete("/orgs/{org}/roles/{id}", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, s.DeleteRole(r.Context(), a, org, id)
	}))
	rt.Get("/orgs/{org}/members", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		list, err := s.Members(r.Context(), a, org)
		return map[string]any{"data": list}, err
	}))
	rt.Post("/orgs/{org}/access", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		var in GrantInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.Grant(r.Context(), a, org, in)
	}))
	rt.Post("/orgs/{org}/members/{user}/revoke", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		user, err := idOf(r, "user")
		if err != nil {
			return nil, err
		}
		var in struct {
			StoreIDs []uuid.UUID `json:"store_ids"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&in)
		return nil, s.Revoke(r.Context(), a, org, user, in.StoreIDs)
	}))
	rt.Get("/orgs/{org}/reports/{key}", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		to := time.Now().UTC()
		from := to.AddDate(0, 0, -29)
		if v, err := time.Parse("2006-01-02", r.URL.Query().Get("from")); err == nil {
			from = v
		}
		if v, err := time.Parse("2006-01-02", r.URL.Query().Get("to")); err == nil {
			to = v
		}
		return s.Report(r.Context(), a, org, chi.URLParam(r, "key"), from, to)
	}))
	rt.Get("/orgs/{org}/product-sync", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		list, err := s.Links(r.Context(), a, org)
		return map[string]any{"data": list}, err
	}))
	rt.Post("/orgs/{org}/product-sync", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		var in SyncInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		list, err := s.CreateSync(r.Context(), a, org, in)
		return map[string]any{"data": list}, err
	}))
	rt.Post("/orgs/{org}/product-sync/{id}/resolve", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		var in struct {
			Field    string `json:"field"`
			Decision string `json:"decision"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return nil, s.Resolve(r.Context(), a, org, id, in.Field, in.Decision)
	}))
	rt.Delete("/orgs/{org}/product-sync/{id}", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, s.RemoveSync(r.Context(), a, org, id)
	}))
	rt.Get("/orgs/{org}/templates", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		list, err := s.Templates(r.Context(), a, org)
		return map[string]any{"data": list}, err
	}))
	rt.Post("/orgs/{org}/templates", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		var in TemplateInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.SaveTemplate(r.Context(), a, org, nil, in)
	}))
	rt.Put("/orgs/{org}/templates/{id}", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		var in TemplateInput
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		return s.SaveTemplate(r.Context(), a, org, &id, in)
	}))
	rt.Post("/orgs/{org}/templates/{id}/push", write, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		id, err := idOf(r, "id")
		if err != nil {
			return nil, err
		}
		var in struct {
			StoreIDs []uuid.UUID `json:"store_ids"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&in)
		list, err := s.Push(r.Context(), a, org, id, in.StoreIDs)
		return map[string]any{"data": list}, err
	}))
	rt.Get("/orgs/{org}/audit-log", read, s.h(func(r *http.Request, a Actor, org uuid.UUID) (any, error) {
		list, err := s.AuditLog(r.Context(), a, org)
		return map[string]any{"data": list}, err
	}))
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)).Decode(v); err != nil {
		return errs.Invalid("invalid_json", "The request body isn't valid JSON.")
	}
	return nil
}

func idOf(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func (s *Service) h(fn func(r *http.Request, a Actor, org uuid.UUID) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, _ := oauth.PrincipalFrom(r.Context())
		u, err := s.ids.UserByID(r.Context(), p.UserID)
		if err != nil {
			httpx.WriteError(w, r, errs.Unauthenticated("invalid_token", "The access token is invalid or expired."))
			return
		}
		org, err := uuid.Parse(chi.URLParam(r, "org"))
		if err != nil {
			httpx.WriteError(w, r, ErrNotFound)
			return
		}
		out, err := fn(r, Actor{UserID: u.ID, Name: firstNonEmpty(u.Name, u.Email)}, org)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if out == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if x != "" {
			return x
		}
	}
	return ""
}
