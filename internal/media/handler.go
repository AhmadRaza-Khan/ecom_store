package media

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// StoreRoutes mounts the file library API. Access depends on the upload
// purpose / library permission, so routes are open to members and the service
// enforces settings.files or products.edit (authz.Require in every method).
func (s *Service) StoreRoutes(rt *authz.Router) {
	member := authz.Decl{AnyMember: true}
	rt.Post("/files/uploads", authz.Decl{AnyMember: true, NoAudit: true, Why: "audited on completion"}, s.httpCreateUpload)
	rt.Post("/files/uploads/{id}/complete", member, s.httpCompleteUpload)
	rt.Post("/files/imports", member, s.httpImport)
	rt.Get("/files", member, s.httpList)
	rt.Get("/files/storage", member, s.httpStorage)
	rt.Get("/files/{id}", member, s.httpGet)
	rt.Patch("/files/{id}", member, s.httpUpdate)
	rt.Delete("/files/{id}", member, s.httpDelete)
	rt.Get("/files/{id}/usage", member, s.httpUsage)
	rt.Get("/files/{id}/download", member, s.httpDownload)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return uuid.Nil, ErrAssetNotFound
	}
	return id, nil
}

func (s *Service) httpCreateUpload(w http.ResponseWriter, r *http.Request) {
	var in UploadRequest
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	t, err := s.CreateUpload(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, t)
}

func (s *Service) httpCompleteUpload(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, ErrUploadNotFound)
		return
	}
	a, err := s.CompleteUpload(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, a)
}

func (s *Service) httpImport(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL     string `json:"url"`
		Purpose string `json:"purpose"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := s.ImportURL(r.Context(), in.URL, in.Purpose)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, a)
}

type listCursor struct {
	T  time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := ListFilter{Kind: q.Get("kind"), Query: q.Get("q"), Limit: 50}
	if l, err := strconv.Atoi(q.Get("limit")); err == nil {
		f.Limit = l
	}
	if after := q.Get("after"); after != "" {
		var c listCursor
		raw, err := base64.RawURLEncoding.DecodeString(after)
		if err != nil || json.Unmarshal(raw, &c) != nil {
			httpx.WriteError(w, r, errs.Invalid("invalid_cursor", "Invalid pagination cursor."))
			return
		}
		f.Before = &struct {
			T  time.Time
			ID uuid.UUID
		}{c.T, c.ID}
	}
	list, more, err := s.List(r.Context(), f)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pi := map[string]any{"has_next_page": more}
	if more && len(list) > 0 {
		last := list[len(list)-1]
		raw, _ := json.Marshal(listCursor{T: last.CreatedAt, ID: last.ID})
		pi["end_cursor"] = base64.RawURLEncoding.EncodeToString(raw)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list, "page_info": pi})
}

func (s *Service) httpStorage(w http.ResponseWriter, r *http.Request) {
	u, err := s.StorageUsage(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, u)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := s.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, a)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in MetaUpdate
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	a, err := s.UpdateMeta(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, a)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.Delete(r.Context(), id, r.URL.Query().Get("force") == "true"); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpUsage(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	refs, err := s.Usage(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if refs == nil {
		refs = []Reference{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": refs})
}

func (s *Service) httpDownload(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	u, err := s.DownloadURL(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	http.Redirect(w, r, u, http.StatusFound) //nolint:gosec // G710: u is our own presigned storage URL
}
