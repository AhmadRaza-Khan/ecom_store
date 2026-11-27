package upsell

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts Marketing › Post-purchase offers.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/post-purchase-offers", authz.Decl{Permission: authz.MarketingView}, s.httpList)
	rt.Post("/post-purchase-offers", authz.Decl{Permission: authz.MarketingManage}, s.httpCreate)
	rt.Get("/post-purchase-offers/{id}", authz.Decl{Permission: authz.MarketingView}, s.httpGet)
	rt.Put("/post-purchase-offers/{id}", authz.Decl{Permission: authz.MarketingManage}, s.httpUpdate)
	rt.Delete("/post-purchase-offers/{id}", authz.Decl{Permission: authz.MarketingManage}, s.httpDelete)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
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

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	list, err := s.Offers(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.GetOffer(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	var in OfferInput
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.CreateOffer(r.Context(), in)
	reply(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	var in OfferInput
	if err := httpx.DecodeJSON(w, r, &in, 32<<10); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateOffer(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteOffer(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}
