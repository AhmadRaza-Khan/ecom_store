package downloads

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes: a product's files, and an order's downloads (admin).
func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.ProductsView}
	edit := authz.Decl{Permission: authz.ProductsEdit}
	rt.Get("/products/{id}/files", view, s.httpFiles)
	rt.Post("/products/{id}/files", edit, s.httpAddFile)
	rt.Patch("/products/{id}/files/{file_id}", edit, s.httpUpdateFile)
	rt.Delete("/products/{id}/files/{file_id}", edit, s.httpDeleteFile)
	rt.Get("/orders/{id}/downloads", authz.Decl{Permission: authz.OrdersView}, s.httpOrderDownloads)
	rt.Post("/orders/{id}/downloads/{download_id}/reset", authz.Decl{Permission: authz.OrdersEdit}, s.httpReset)
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func uuidParam(r *http.Request, name string, notFound error) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, notFound
	}
	return id, nil
}

var errProductNotFound = errs.NotFound("product_not_found", "Product not found.")

func (s *Service) httpFiles(w http.ResponseWriter, r *http.Request) {
	pid, err := uuidParam(r, "id", errProductNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	list, err := s.Files(r.Context(), pid)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpAddFile(w http.ResponseWriter, r *http.Request) {
	pid, err := uuidParam(r, "id", errProductNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	var in FileInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	f, err := s.AddFile(r.Context(), pid, in)
	reply(w, r, http.StatusCreated, f, err)
}

func (s *Service) httpUpdateFile(w http.ResponseWriter, r *http.Request) {
	pid, err := uuidParam(r, "id", errProductNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	fid, err := uuidParam(r, "file_id", ErrNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	var in FileInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	f, err := s.UpdateFile(r.Context(), pid, fid, in)
	reply(w, r, http.StatusOK, f, err)
}

func (s *Service) httpDeleteFile(w http.ResponseWriter, r *http.Request) {
	pid, err := uuidParam(r, "id", errProductNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	fid, err := uuidParam(r, "file_id", ErrNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	reply(w, r, http.StatusNoContent, nil, s.DeleteFile(r.Context(), pid, fid))
}

var errOrderNotFound = errs.NotFound("order_not_found", "Order not found.")

func (s *Service) httpOrderDownloads(w http.ResponseWriter, r *http.Request) {
	oid, err := uuidParam(r, "id", errOrderNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	list, err := s.OrderDownloads(r.Context(), oid)
	reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpReset(w http.ResponseWriter, r *http.Request) {
	oid, err := uuidParam(r, "id", errOrderNotFound)
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	did, err := uuidParam(r, "download_id", errs.NotFound("download_not_found", "Download not found."))
	if err != nil {
		reply(w, r, 0, nil, err)
		return
	}
	d, err := s.Reset(r.Context(), oid, did)
	reply(w, r, http.StatusOK, d, err)
}
