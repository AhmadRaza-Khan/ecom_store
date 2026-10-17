package controls

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// StoreRoutes: what the admin shell reads (flags gate UI, announcements
// show as a banner or in the news feed).
func (s *Service) StoreRoutes(rt *authz.Router) {
	member := authz.Decl{AnyMember: true}
	rt.Get("/feature-flags", member, s.httpFlags)
	rt.Get("/announcements", member, s.httpAnnouncements)
	// A dismissal is the user's own preference, not a store change.
	rt.Post("/announcements/{id}/dismiss", authz.Decl{AnyMember: true, NoAudit: true, Why: "a personal UI preference"}, s.httpDismiss)
}

func (s *Service) target(r *http.Request) Target {
	sc, _ := tenancy.FromContext(r.Context())
	return s.TargetOf(r.Context(), sc)
}

func (s *Service) httpFlags(w http.ResponseWriter, r *http.Request) {
	flags, err := s.EnabledFor(r.Context(), s.target(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"enabled": flags})
}

func (s *Service) httpAnnouncements(w http.ResponseWriter, r *http.Request) {
	e, _ := authz.FromContext(r.Context())
	list, err := s.Announcements(r.Context(), s.target(r), e.UserID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	m := s.Maintenance(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list, "maintenance": m})
}

func (s *Service) httpDismiss(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errNoAnnouncement)
		return
	}
	e, _ := authz.FromContext(r.Context())
	if e.Support != nil {
		httpx.WriteError(w, r, errs.Forbidden("support_read_only", "Support sessions don't dismiss the merchant's announcements."))
		return
	}
	if err := s.Dismiss(r.Context(), id, e.UserID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
