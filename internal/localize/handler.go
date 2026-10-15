package localize

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts Settings › Languages and Storefront › Translate under
// /admin/v1/stores/{store_id} (specs 28 §7).
func (s *Service) StoreRoutes(rt *authz.Router) {
	settings := authz.Decl{Permission: authz.SettingsGeneral}
	content := authz.Decl{Permission: authz.OnlineContent}
	respond := func(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		httpx.WriteJSON(w, status, v)
	}
	noContent := func(w http.ResponseWriter, r *http.Request, err error) {
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	rt.Get("/locales", settings, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Locales(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/locales", settings, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Locale string `json:"locale"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		noContent(w, r, s.AddLocale(r.Context(), in.Locale))
	})
	rt.Patch("/locales/{locale}", settings, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Published *bool `json:"published"`
			Primary   bool  `json:"primary"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		code := chi.URLParam(r, "locale")
		var err error
		if in.Published != nil {
			err = s.SetPublished(r.Context(), code, *in.Published)
		}
		if err == nil && in.Primary {
			err = s.SetPrimary(r.Context(), code)
		}
		noContent(w, r, err)
	})
	rt.Delete("/locales/{locale}", settings, func(w http.ResponseWriter, r *http.Request) {
		noContent(w, r, s.RemoveLocale(r.Context(), chi.URLParam(r, "locale")))
	})
	rt.Put("/localization/settings", settings, func(w http.ResponseWriter, r *http.Request) {
		var in Settings
		if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.UpdateSettings(r.Context(), in)
		respond(w, r, http.StatusOK, out, err)
	})

	rt.Get("/translations/resources", content, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		out, err := s.List(r.Context(), q.Get("type"), q.Get("locale"), q.Get("q"), q.Get("status"), offset)
		respond(w, r, http.StatusOK, map[string]any{"data": out, "types": ResourceTypes}, err)
	})
	rt.Get("/translations", content, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		out, err := s.Get(r.Context(), q.Get("resource_type"), q.Get("resource_id"), q.Get("locale"))
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Put("/translations", content, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ResourceType string            `json:"resource_type"`
			ResourceID   string            `json:"resource_id"`
			Locale       string            `json:"locale"`
			Values       map[string]string `json:"values"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<20); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Put(r.Context(), in.ResourceType, in.ResourceID, in.Locale, in.Values)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/translations/auto", content, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ResourceType string `json:"resource_type"`
			ResourceID   string `json:"resource_id"`
			Locale       string `json:"locale"`
			Outdated     bool   `json:"outdated"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Auto(r.Context(), in.ResourceType, in.ResourceID, in.Locale, in.Outdated)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Get("/translations/export", authz.Decl{Permission: authz.OnlineContent}, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		locale := q.Get("locale")
		var types []string
		if t := q.Get("types"); t != "" {
			types = strings.Split(t, ",")
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="translations-`+strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r == '-' {
				return r
			}
			return -1
		}, locale)+`.csv"`)
		_, _ = w.Write([]byte("\xef\xbb\xbf")) // BOM: Excel opens UTF-8 (Arabic) correctly
		if err := s.Export(r.Context(), locale, types, w); err != nil {
			if e := errs.As(err); e != nil {
				s.log.WarnContext(r.Context(), "translations export", "error", err)
			}
		}
	})
	rt.Post("/translations/import", content, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Import(r.Context(), http.MaxBytesReader(w, r.Body, 20<<20))
		respond(w, r, http.StatusOK, out, err)
	})
}
