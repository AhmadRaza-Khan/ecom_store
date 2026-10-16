package marketing

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/analytics"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the admin API: Marketing (overview, campaigns,
// automations, feeds), SEO tools and abandoned checkout reminders.
func (s *Service) StoreRoutes(rt *authz.Router) {
	view, manage := authz.Decl{Permission: authz.MarketingView}, authz.Decl{Permission: authz.MarketingManage}
	rt.Get("/marketing/overview", view, s.httpOverview)
	rt.Post("/marketing/email-preview", authz.Decl{Permission: authz.MarketingView, NoAudit: true, Why: "read-only: renders a preview"}, s.httpPreview)
	rt.Post("/marketing/email-test", manage, s.httpTest)
	rt.Get("/marketing/audience", view, s.httpAudience)

	rt.Get("/campaigns", view, s.httpCampaigns)
	rt.Post("/campaigns", manage, s.httpCreateCampaign)
	rt.Get("/campaigns/{id}", view, s.httpCampaign)
	rt.Put("/campaigns/{id}", manage, s.httpUpdateCampaign)
	rt.Delete("/campaigns/{id}", manage, s.httpDeleteCampaign)
	rt.Post("/campaigns/{id}/duplicate", manage, s.httpDuplicateCampaign)
	rt.Post("/campaigns/{id}/schedule", manage, s.httpScheduleCampaign)
	rt.Post("/campaigns/{id}/cancel", manage, s.httpCancelCampaign)

	rt.Get("/marketing/flows", view, s.httpFlows)
	rt.Get("/marketing/flows/recipes", view, s.httpRecipes)
	rt.Post("/marketing/flows", manage, s.httpCreateFlow)
	rt.Get("/marketing/flows/{id}", view, s.httpFlow)
	rt.Put("/marketing/flows/{id}", manage, s.httpUpdateFlow)
	rt.Post("/marketing/flows/{id}/status", manage, s.httpFlowStatus)
	rt.Delete("/marketing/flows/{id}", manage, s.httpDeleteFlow)

	rt.Get("/feeds", view, s.httpFeeds)
	rt.Post("/feeds", manage, s.httpCreateFeed)
	rt.Put("/feeds/{id}", manage, s.httpUpdateFeed)
	rt.Delete("/feeds/{id}", manage, s.httpDeleteFeed)
	rt.Post("/feeds/{id}/rotate", manage, s.httpRotateFeed)
	rt.Get("/feeds/{id}/check", view, s.httpCheckFeed)

	rt.Get("/seo/products", authz.Decl{Permission: authz.ProductsView}, s.httpSEOProducts)
	rt.Put("/seo/products", authz.Decl{Permission: authz.ProductsEdit}, s.httpUpdateSEO)
	rt.Get("/seo/alt-text", authz.Decl{Permission: authz.ProductsView}, s.httpAltText)
	rt.Put("/seo/alt-text", authz.Decl{Permission: authz.ProductsEdit}, s.httpUpdateAltText)
	rt.Post("/seo/link-check", authz.Decl{Permission: authz.OnlineContent, NoAudit: true, Why: "read-only: checks links, changes nothing"}, s.httpCheckLinks)
	rt.Get("/seo/structured-data", authz.Decl{Permission: authz.ProductsView}, s.httpStructuredData)

	rt.Post("/abandoned-checkouts/{id}/send-recovery", authz.Decl{Permission: authz.OrdersEdit}, s.httpSendRecovery)
}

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

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	err := httpx.DecodeJSON(w, r, &v, 2<<20)
	return v, err
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) httpOverview(w http.ResponseWriter, r *http.Request) {
	rg, err := analytics.ParseRange(r.Context(), r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Overview(r.Context(), rg)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[EmailDraft](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	html, err := s.Preview(r.Context(), in)
	reply(w, r, http.StatusOK, map[string]string{"html": html}, err)
}

func (s *Service) httpTest(w http.ResponseWriter, r *http.Request) {
	in, err := decode[EmailDraft](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	reply(w, r, 0, nil, s.SendTest(r.Context(), in))
}

func (s *Service) httpAudience(w http.ResponseWriter, r *http.Request) {
	var seg *uuid.UUID
	if v := r.URL.Query().Get("segment_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			seg = &id
		}
	}
	days, _ := strconv.Atoi(r.URL.Query().Get("exclude_recent_days"))
	out, err := s.AudienceSize(r.Context(), seg, min(max(days, 0), 365))
	reply(w, r, http.StatusOK, out, err)
}

// ---------- campaigns ----------

func (s *Service) httpCampaigns(w http.ResponseWriter, r *http.Request) {
	list, err := s.Campaigns(r.Context(), r.URL.Query().Get("status"))
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateCampaign(w http.ResponseWriter, r *http.Request) {
	in, err := decode[CampaignInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreateCampaign(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Campaign(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[CampaignInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateCampaign(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteCampaign(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpDuplicateCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.DuplicateCampaign(r.Context(), id)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpScheduleCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		At      *time.Time `json:"scheduled_at"`
		Version int        `json:"version"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.ScheduleCampaign(r.Context(), id, in.At, in.Version)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCancelCampaign(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CancelCampaign(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

// ---------- automations ----------

func (s *Service) httpFlows(w http.ResponseWriter, r *http.Request) {
	list, err := s.Flows(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpRecipes(w http.ResponseWriter, r *http.Request) {
	reply(w, r, http.StatusOK, map[string]any{"data": Recipes(current(r.Context()).PrimaryLocale)}, nil)
}

func (s *Service) httpCreateFlow(w http.ResponseWriter, r *http.Request) {
	in, err := decode[FlowInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreateFlow(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpFlow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Flow(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateFlow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[FlowInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateFlow(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpFlowStatus(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Status  string `json:"status"`
		Version int    `json:"version"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.SetFlowStatus(r.Context(), id, in.Status, in.Version)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteFlow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteFlow(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

// ---------- feeds ----------

func (s *Service) httpFeeds(w http.ResponseWriter, r *http.Request) {
	list, err := s.Feeds(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateFeed(w http.ResponseWriter, r *http.Request) {
	in, err := decode[FeedInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreateFeed(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpUpdateFeed(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[FeedInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateFeed(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteFeed(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteFeed(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpRotateFeed(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.RotateFeedToken(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCheckFeed(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CheckFeed(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

// ---------- SEO ----------

func (s *Service) httpSEOProducts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, next, err := s.SEOProducts(r.Context(), q.Get("q"), q.Get("filter"), limit, q.Get("after"))
	reply(w, r, http.StatusOK, map[string]any{"data": list, "page_info": map[string]any{"has_next_page": next != "", "end_cursor": next}}, err)
}

func (s *Service) httpUpdateSEO(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Products []SEOUpdate `json:"products"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	n, err := s.UpdateSEO(r.Context(), in.Products)
	reply(w, r, http.StatusOK, map[string]int{"updated": n}, err)
}

func (s *Service) httpAltText(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	out, err := s.AltText(r.Context(), limit, r.URL.Query().Get("after"))
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateAltText(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Images []AltUpdate `json:"images"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	n, err := s.UpdateAltText(r.Context(), in.Images)
	reply(w, r, http.StatusOK, map[string]int{"updated": n}, err)
}

func (s *Service) httpCheckLinks(w http.ResponseWriter, r *http.Request) {
	out, err := s.CheckLinks(r.Context())
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpStructuredData(w http.ResponseWriter, r *http.Request) {
	out, err := s.StructuredData(r.Context())
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpSendRecovery(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.SendRecovery(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}
