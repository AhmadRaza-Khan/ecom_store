package engage

import (
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
)

// StoreRoutes mounts the admin side: review moderation, return requests,
// staff COD confirmation, wishlist and back-in-stock insights.
func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/reviews", authz.Decl{Permission: authz.ReviewsView}, s.httpReviews)
	rt.Patch("/reviews/{id}", authz.Decl{Permission: authz.ReviewsModerate}, s.httpModerate)
	rt.Delete("/reviews/{id}", authz.Decl{Permission: authz.ReviewsModerate}, s.httpDeleteReview)
	rt.Post("/reviews/bulk", authz.Decl{Permission: authz.ReviewsModerate}, s.httpBulkReviews)
	rt.Patch("/reviews/{id}/media/{media_id}", authz.Decl{Permission: authz.ReviewsModerate}, s.httpModerateMedia)
	rt.Post("/reviews/import", authz.Decl{Permission: authz.ReviewsModerate}, s.httpImportReviews)
	rt.Get("/returns", authz.Decl{Permission: authz.OrdersView}, s.httpReturns)
	rt.Get("/returns/{id}", authz.Decl{Permission: authz.OrdersView}, s.httpReturn)
	rt.Post("/returns/{id}", authz.Decl{Permission: authz.ReturnsManage}, s.httpUpdateReturn)
	rt.Get("/orders/{id}/returns", authz.Decl{Permission: authz.OrdersView}, s.httpOrderReturns)
	rt.Post("/orders/{id}/cod-confirm", authz.Decl{Permission: authz.OrdersEdit}, s.httpStaffCOD)
	rt.Get("/features/wishlist/insights", authz.Decl{Permission: authz.ProductsView}, s.httpWishInsights)
	rt.Get("/features/back_in_stock/insights", authz.Decl{Permission: authz.ProductsView}, s.httpStockInsights)
	rt.Get("/features/back_in_stock/export", authz.Decl{Permission: authz.CustomersViewPII}, s.httpStockExport)
	rt.Post("/features/back_in_stock/variants/{id}/send", authz.Decl{Permission: authz.ProductsEdit}, s.httpStockSendNow)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) httpReviews(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ReviewFilter{Status: q.Get("status"), Query: q.Get("q"), Kind: q.Get("kind"), Photos: q.Get("photos")}
	f.Rating, _ = strconv.Atoi(q.Get("rating"))
	f.Page, _ = strconv.Atoi(q.Get("page"))
	if v := q.Get("product_id"); v != "" {
		if id, err := uuid.Parse(v); err == nil {
			f.ProductID = &id
		}
	}
	list, counts, more, err := s.Reviews(r.Context(), f)
	reply(w, r, http.StatusOK, map[string]any{"data": list, "counts": counts, "has_more": more}, err)
}

func (s *Service) httpModerate(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[ModerateInput](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Moderate(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteReview(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.DeleteReview(r.Context(), id)
	}
	reply(w, r, 0, nil, err)
}

func (s *Service) httpBulkReviews(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		IDs    []uuid.UUID `json:"ids"`
		Action string      `json:"action"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	n, err := s.BulkModerate(r.Context(), in.IDs, in.Action)
	reply(w, r, http.StatusOK, map[string]int{"updated": n}, err)
}

func (s *Service) httpReturns(w http.ResponseWriter, r *http.Request) {
	list, err := s.Returns(r.Context(), r.URL.Query().Get("status"), nil)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpReturn(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.Return(r.Context(), id)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpOrderReturns(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	list, err := s.Returns(r.Context(), "", &id)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpUpdateReturn(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	in, err := decode[ReturnAction](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.UpdateReturn(r.Context(), id, in)
	reply(w, r, http.StatusOK, out, err)
}

func (s *Service) httpStaffCOD(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.StaffConfirmCOD(r.Context(), id)
	}
	reply(w, r, http.StatusOK, map[string]string{"cod_status": "confirmed"}, err)
}

func (s *Service) httpWishInsights(w http.ResponseWriter, r *http.Request) {
	list, n, err := s.MostWished(r.Context())
	reply(w, r, http.StatusOK, map[string]any{"data": list, "customers": n}, err)
}

func (s *Service) httpStockInsights(w http.ResponseWriter, r *http.Request) {
	var product *uuid.UUID
	if v, err := uuid.Parse(r.URL.Query().Get("product_id")); err == nil {
		product = &v
	}
	list, err := s.StockDemand(r.Context(), product)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpModerateMedia(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	mid, err := uuid.Parse(chi.URLParam(r, "media_id"))
	if err != nil {
		reply(w, r, 0, nil, ErrNotFound)
		return
	}
	in, err := decode[struct {
		Status string `json:"status"`
	}](w, r)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	out, err := s.ModerateMedia(r.Context(), id, mid, in.Status)
	reply(w, r, http.StatusOK, out, err)
}

// httpImportReviews takes a CSV export (the body, up to 20 MB).
func (s *Service) httpImportReviews(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 20<<20))
	if err != nil {
		reply(w, r, 0, nil, fieldErr("file", "too_large", "Use a file under 20 MB."))
		return
	}
	out, err := s.ImportReviews(r.Context(), data)
	reply(w, r, http.StatusOK, out, err)
}
