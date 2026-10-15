package couriers

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts courier accounts (Settings > Shipping) and shipping
// labels (the order page).
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/couriers", authz.Decl{Permission: authz.SettingsShipping}, s.httpAccounts)
	rt.Put("/couriers/{carrier}", authz.Decl{Permission: authz.SettingsShipping}, s.httpUpdateAccount)
	rt.Post("/couriers/{carrier}/test", authz.Decl{Permission: authz.SettingsShipping, NoAudit: true, Why: "read-only connection check"}, s.httpTestAccount)

	rt.Get("/orders/{id}/shipping-labels/options", authz.Decl{Permission: authz.OrdersFulfill}, s.httpOptions)
	rt.Post("/orders/{id}/shipping-labels/quotes", authz.Decl{Permission: authz.OrdersFulfill, NoAudit: true, Why: "price lookup, nothing changes"}, s.httpQuotes)
	rt.Post("/orders/{id}/shipping-labels", authz.Decl{Permission: authz.OrdersFulfill}, s.httpBuy)
	rt.Get("/orders/{id}/shipments", authz.Decl{Permission: authz.OrdersView}, s.httpShipments)
	rt.Get("/shipments/{id}/label", authz.Decl{Permission: authz.OrdersFulfill}, s.httpLabel)
	rt.Post("/shipments/{id}/cancel", authz.Decl{Permission: authz.OrdersFulfill}, s.httpCancel)
	rt.Post("/shipments/{id}/track", authz.Decl{Permission: authz.OrdersFulfill, NoAudit: true, Why: "tracking refresh"}, s.httpTrack)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func (s *Service) httpAccounts(w http.ResponseWriter, r *http.Request) {
	out, err := s.Accounts(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpUpdateAccount(w http.ResponseWriter, r *http.Request) {
	var in AccountInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.UpdateAccount(r.Context(), chi.URLParam(r, "carrier"), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpTestAccount(w http.ResponseWriter, r *http.Request) {
	if err := s.TestAccount(r.Context(), chi.URLParam(r, "carrier")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Service) httpOptions(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fo, err := uuid.Parse(r.URL.Query().Get("fulfillment_order_id"))
	if err != nil {
		httpx.WriteError(w, r, errs.Invalid("invalid_fulfillment_order", "Choose what to ship."))
		return
	}
	out, err := s.Options(r.Context(), id, fo)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpQuotes(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in LabelInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Quotes(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpBuy(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in LabelInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.BuyLabel(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func (s *Service) httpShipments(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Shipments(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

func (s *Service) httpLabel(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pdf, name, err := s.Label(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/pdf")
	h.Set("Content-Disposition", `inline; filename="`+name+`"`)
	h.Set("Content-Length", strconv.Itoa(len(pdf)))
	h.Set("Cache-Control", "private, no-store")
	_, _ = w.Write(pdf)
}

func (s *Service) httpCancel(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.CancelLabel(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpTrack(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Refresh(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
