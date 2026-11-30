package ai

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// assistRoutes: drafts, the brand profile, the assistant and image tools
// (specs-v2/54).
func (s *Service) assistRoutes(rt *authz.Router, respond func(http.ResponseWriter, *http.Request, int, any, error),
	idParam func(*http.Request, string) (uuid.UUID, error)) {
	use := authz.Decl{Permission: authz.AIUse}
	read := authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "read-only AI views"}
	decode := func(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
		if err := httpx.DecodeJSON(w, r, v, limit); err != nil {
			httpx.WriteError(w, r, err)
			return false
		}
		return true
	}
	withID := func(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			id, err := idParam(r, "id")
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			fn(w, r, id)
		}
	}

	rt.Get("/ai/brand", authz.Decl{AnyMember: true, NoAudit: true, Why: "read-only settings"}, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Brand(r.Context())
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Put("/ai/brand", authz.Decl{Permission: authz.SettingsGeneral}, func(w http.ResponseWriter, r *http.Request) {
		var in BrandProfile
		if !decode(w, r, &in, 64<<10) {
			return
		}
		out, err := s.SaveBrand(r.Context(), in)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Post("/ai/generate", authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "returns a draft; nothing is saved"},
		func(w http.ResponseWriter, r *http.Request) {
			var in GenerateInput
			if !decode(w, r, &in, 64<<10) {
				return
			}
			out, err := s.Generate(r.Context(), in)
			respond(w, r, http.StatusOK, out, err)
		})

	rt.Get("/ai/assistant/conversations", read, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Conversations(r.Context())
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})
	rt.Get("/ai/assistant/conversations/{id}", read, withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.AssistantConversation(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	}))
	rt.Delete("/ai/assistant/conversations/{id}", authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "the person's own conversation"},
		withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
			if err := s.DeleteConversation(r.Context(), id); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	rt.Post("/ai/assistant/ask", authz.Decl{Permission: authz.AIUse, NoAudit: true, Why: "a question; proposed changes go through their own routes"},
		func(w http.ResponseWriter, r *http.Request) {
			var in AskInput
			if !decode(w, r, &in, 16<<10) {
				return
			}
			out, err := s.Ask(r.Context(), in)
			respond(w, r, http.StatusOK, out, err)
		})
	rt.Post("/ai/assistant/conversations/{id}/actions/{action}", authz.Decl{Permission: authz.AIUse, NoAudit: true,
		Why: "records the outcome shown in the panel; the change itself is audited by its own route"},
		withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
			var in struct {
				Status string `json:"status"`
				Link   string `json:"link"`
			}
			if !decode(w, r, &in, 4<<10) {
				return
			}
			if err := s.MarkAction(r.Context(), id, chi.URLParam(r, "action"), in.Status, in.Link); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))

	rt.Post("/ai/images/edits", use, func(w http.ResponseWriter, r *http.Request) {
		var in ImageEditInput
		if !decode(w, r, &in, 4<<10) {
			return
		}
		out, err := s.StartImageEdit(r.Context(), in)
		respond(w, r, http.StatusAccepted, out, err)
	})
	rt.Get("/ai/images/edits/{id}", read, withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.GetImageEdit(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	}))
}
