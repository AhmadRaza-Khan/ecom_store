package opsapi

import (
	"net/http"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/themestore"
)

// The theme store's review queue, listings, moderation and refunds
// (specs-v2/47 §3).

func (s *Service) themeStore() (*themestore.Service, error) {
	if s.d.Services == nil || s.d.Services.ThemeStore == nil {
		return nil, errs.Unavailable("theme_store_unavailable", "The theme store isn't running.", nil)
	}
	return s.d.Services.ThemeStore, nil
}

func (s *Service) httpThemeQueue(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
	if err != nil {
		return nil, err
	}
	vs, err := ts.Queue(r.Context(), r.URL.Query().Get("status"))
	return map[string]any{"data": vs}, err
}

func (s *Service) httpThemeVersion(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	v, l, err := ts.VersionDetail(r.Context(), id)
	return map[string]any{"version": v, "listing": l, "min_lighthouse": themestore.MinLighthouse}, err
}

func (s *Service) httpThemeDecide(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ts, err := s.themeStore()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in themestore.Decision
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return ts.Decide(r.Context(), id, in, actor(o))
}

func (s *Service) httpThemeListings(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
	if err != nil {
		return nil, err
	}
	ls, err := ts.OpsListings(r.Context(), r.URL.Query().Get("status"))
	return map[string]any{"data": ls}, err
}

func (s *Service) httpThemeListing(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
	if err != nil {
		return nil, err
	}
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	l, reviews, err := ts.OpsListing(r.Context(), id)
	return map[string]any{"listing": l, "reviews": reviews}, err
}

func (s *Service) httpThemeListingStatus(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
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
	return ts.SetStatus(r.Context(), id, in.Status, in.Note)
}

func (s *Service) httpThemeRevenueShare(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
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
	return ts.SetRevenueShare(r.Context(), id, in.Percent)
}

func (s *Service) httpThemeReviewHidden(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ts, err := s.themeStore()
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
	return map[string]bool{"ok": true}, ts.HideReview(r.Context(), id, in.Hidden)
}

// Purchase refunds: SkipCash has no refund API, so ops returns the money in
// its portal and records it here.
func (s *Service) httpPurchaseRefunds(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	rows, err := s.billing().PendingRefunds(r.Context())
	return map[string]any{"data": rows}, err
}

func (s *Service) httpPurchaseRefundPaid(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Reference string `json:"reference"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Reference == "" {
		return nil, errs.Invalid("reference_required", "Give the gateway's refund reference.")
	}
	return map[string]bool{"ok": true}, s.billing().MarkRefundPaid(r.Context(), id, in.Reference, actor(o))
}
