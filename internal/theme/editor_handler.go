package theme

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// editorRoutes: the visual editor API (specs 20 §7).
func (s *Service) editorRoutes(rt *authz.Router, storefrontURL func(handle string) string) {
	customize := authz.Decl{Permission: authz.ThemesCustomize}
	rt.Get("/themes/{id}/editor/state", customize, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			out, err := s.State(ctx, id, r.URL.Query().Get("template"))
			respond(w, r, http.StatusOK, out, err)
		})
	})
	rt.Put("/themes/{id}/editor/draft", authz.Decl{Permission: authz.ThemesCustomize, NoAudit: true, Why: "unsaved editor draft; audited when saved"},
		func(w http.ResponseWriter, r *http.Request) {
			withID(w, r, func(ctx context.Context, id uuid.UUID) {
				var in DraftInput
				if err := httpx.DecodeJSON(w, r, &in, 2<<20); err != nil {
					httpx.WriteError(w, r, err)
					return
				}
				out, err := s.ApplyDraft(ctx, id, in)
				respond(w, r, http.StatusOK, out, err)
			})
		})
	rt.Delete("/themes/{id}/editor/draft", customize, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			if err := s.DiscardDraft(ctx, id); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	rt.Post("/themes/{id}/editor/save", customize, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			files, err := s.SaveDraft(ctx, id)
			respond(w, r, http.StatusOK, map[string]any{"files": files}, err)
		})
	})
	rt.Post("/themes/{id}/templates", customize, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			var in struct {
				Type   string `json:"type"`
				Suffix string `json:"suffix"`
				From   string `json:"from"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			p, err := s.CreateTemplate(ctx, id, in.Type, in.Suffix, in.From)
			respond(w, r, http.StatusCreated, map[string]any{"path": p}, err)
		})
	})
	rt.Post("/themes/{id}/preview-links", authz.Decl{Permission: authz.ThemesView}, func(w http.ResponseWriter, r *http.Request) {
		withID(w, r, func(ctx context.Context, id uuid.UUID) {
			p, err := s.ShareLink(ctx, id, storefrontURL(current(ctx).Handle))
			respond(w, r, http.StatusCreated, p, err)
		})
	})
}
