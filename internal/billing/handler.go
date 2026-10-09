package billing

import (
	"net/http"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// StoreRoutes: the Plan page. Changing plans and paying arrive with phase 4.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/billing/subscription", authz.Decl{Permission: authz.BillingView}, s.httpSubscription)
}

func (s *Service) httpSubscription(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, _ := tenancy.FromContext(ctx)
	sub, err := s.Subscription(ctx, sc.ID)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	plans, err := s.PublicPlans(ctx)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"subscription": sub, "plans": plans})
}
