package discounts

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// StoreRoutes mounts /admin/v1/stores/{store_id}/discounts*.
func (s *Service) StoreRoutes(rt *authz.Router) {
	view, manage := authz.Decl{Permission: authz.DiscountsView}, authz.Decl{Permission: authz.DiscountsManage}
	rt.Get("/discounts", view, s.httpList)
	rt.Post("/discounts", manage, s.httpCreate)
	rt.Get("/discounts/lookup", view, s.httpLookup)
	rt.Post("/discounts/preview", authz.Decl{Permission: authz.DiscountsView, NoAudit: true, Why: "read-only calculation"}, s.httpPreview)
	rt.Get("/discounts/{id}", view, s.httpGet)
	rt.Put("/discounts/{id}", manage, s.httpUpdate)
	rt.Delete("/discounts/{id}", manage, s.httpDelete)
	rt.Post("/discounts/{id}/activate", manage, s.httpSetActive(true))
	rt.Post("/discounts/{id}/deactivate", manage, s.httpSetActive(false))
	rt.Post("/discounts/{id}/duplicate", manage, s.httpDuplicate)
	rt.Get("/discounts/{id}/codes", view, s.httpCodes)
	rt.Post("/discounts/{id}/codes", manage, s.httpAddCodes)
	rt.Post("/discounts/{id}/codes/generate", manage, s.httpGenerate)
	rt.Get("/discounts/{id}/codes/export", view, s.httpExport)
	rt.Delete("/discounts/{id}/codes/{code_id}", manage, s.httpDeleteCode)
	rt.Get("/discounts/{id}/redemptions", view, s.httpRedemptions)
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	switch {
	case err != nil:
		httpx.WriteError(w, r, err)
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		httpx.WriteJSON(w, status, v)
	}
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var in T
	err := httpx.DecodeJSON(w, r, &in, 4<<20)
	return in, err
}

func param(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func withID(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := param(r, "id")
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		fn(w, r, id)
	}
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, info, err := s.List(r.Context(), Filter{Query: q.Get("q"), Status: q.Get("status"), Method: q.Get("method"), Type: q.Get("type"),
		Limit: limit, After: q.Get("after")})
	respond(w, r, http.StatusOK, map[string]any{"data": list, "page_info": info}, err)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	in, err := decode[Input](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	d, err := s.Create(r.Context(), in)
	respond(w, r, http.StatusCreated, d, err)
}

func (s *Service) httpLookup(w http.ResponseWriter, r *http.Request) {
	d, err := s.Lookup(r.Context(), r.URL.Query().Get("code"))
	respond(w, r, http.StatusOK, d, err)
}

func (s *Service) httpPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[PreviewInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.Preview(r.Context(), in)
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		d, err := s.Get(r.Context(), id)
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[Input](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		d, err := s.Update(r.Context(), id, in)
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.Delete(r.Context(), id))
	})(w, r)
}

func (s *Service) httpSetActive(active bool) http.HandlerFunc {
	return withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		d, err := s.SetActive(r.Context(), id, active)
		respond(w, r, http.StatusOK, d, err)
	})
}

func (s *Service) httpDuplicate(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		d, err := s.Duplicate(r.Context(), id)
		respond(w, r, http.StatusCreated, d, err)
	})(w, r)
}

func (s *Service) httpCodes(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		list, total, err := s.Codes(r.Context(), id, r.URL.Query().Get("q"), page)
		respond(w, r, http.StatusOK, map[string]any{"data": list, "total": total}, err)
	})(w, r)
}

func (s *Service) httpAddCodes(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[struct {
			Codes []string `json:"codes"`
		}](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		n, err := s.AddCodes(r.Context(), id, in.Codes)
		respond(w, r, http.StatusCreated, map[string]int64{"added": n}, err)
	})(w, r)
}

func (s *Service) httpGenerate(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[struct {
			Count  int    `json:"count"`
			Prefix string `json:"prefix"`
			Length int    `json:"length"`
		}](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		n, err := s.GenerateCodes(r.Context(), id, in.Count, in.Prefix, in.Length)
		respond(w, r, http.StatusCreated, map[string]int64{"added": n}, err)
	})(w, r)
}

func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="discount-codes.csv"`)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if err := s.ExportCodes(r.Context(), id, w); err != nil {
			httpx.WriteError(w, r, err)
		}
	})(w, r)
}

func (s *Service) httpDeleteCode(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		cid, err := param(r, "code_id")
		if err == nil {
			err = s.DeleteCode(r.Context(), id, cid)
		}
		respond(w, r, 0, nil, err)
	})(w, r)
}

func (s *Service) httpRedemptions(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		list, err := s.Redemptions(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})(w, r)
}
