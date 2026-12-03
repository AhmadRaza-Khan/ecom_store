package opsapi

import (
	"net/http"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// The App Store's review queue, listings, badge, moderation and the kill
// switch per app and per version (specs-v2/43 §6, spec 31).

func (s *Service) apps() (*apps.Service, error) {
	if s.d.Services == nil || s.d.Services.Apps == nil {
		return nil, errs.Unavailable("apps_unavailable", "The apps platform isn't running.", nil)
	}
	return s.d.Services.Apps, nil
}

func (s *Service) httpAppQueue(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	subs, err := a.OpsSubmissions(r.Context(), r.URL.Query().Get("status"))
	return map[string]any{"data": subs}, err
}

func (s *Service) httpAppSearch(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	list, err := a.OpsPartnerApps(r.Context(), r.URL.Query().Get("q"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpAppDetail(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	return a.OpsApp(r.Context(), id)
}

func (s *Service) httpAppDecide(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in apps.SubmissionDecision
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.DecideSubmission(r.Context(), id, in, actor(o))
}

func (s *Service) httpAppListings(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	ls, err := a.OpsListings(r.Context(), r.URL.Query().Get("status"))
	return map[string]any{"data": ls}, err
}

func (s *Service) httpAppListingStatus(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Status string `json:"status"`
		Note   string `json:"note"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.SetListingStatus(r.Context(), id, in.Status, in.Note, actor(o))
}

func (s *Service) httpAppBadge(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		On bool `json:"on"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.SetBadge(r.Context(), id, in.On, actor(o))
}

func (s *Service) httpAppRevenueShare(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Percent float64 `json:"revenue_share_percent"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.SetRevenueShare(r.Context(), id, in.Percent, actor(o))
}

func (s *Service) httpAppReviewHidden(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Hidden bool `json:"hidden"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, a.SetReviewHidden(r.Context(), id, in.Hidden, actor(o))
}

type killInput struct {
	Disabled bool   `json:"disabled"`
	Reason   string `json:"reason"`
}

// httpAppKill: the kill switch for an app (31): off everywhere, its tokens
// revoked.
func (s *Service) httpAppKill(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in killInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.SetAppDisabled(r.Context(), id, in.Disabled, in.Reason, actor(o))
}

func (s *Service) httpAppVersionKill(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	a, err := s.apps()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in killInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return a.SetVersionDisabled(r.Context(), id, in.Disabled, in.Reason, actor(o))
}
