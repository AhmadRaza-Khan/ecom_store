package customers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/idempotency"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts the admin API under /admin/v1/stores/{store_id}.
func (s *Service) StoreRoutes(rt *authz.Router) {
	view, edit, del := authz.Decl{Permission: authz.CustomersView}, authz.Decl{Permission: authz.CustomersEdit}, authz.Decl{Permission: authz.CustomersDelete}
	export := authz.Decl{Permission: authz.CustomersExport}
	idem := func(h http.HandlerFunc) http.HandlerFunc { return idempotency.Wrap(s.tdb, false, h) }

	rt.Get("/customers", view, s.httpList)
	rt.Get("/customers/count", view, s.httpCount)
	rt.Get("/customers/tags", view, s.httpTags)
	rt.Post("/customers", edit, idem(s.httpCreate))
	rt.Post("/customers/bulk", edit, s.httpBulk) // delete needs customers.delete: checked in the service
	rt.Get("/customers/{id}", view, s.httpGet)
	rt.Patch("/customers/{id}", edit, s.httpUpdate)
	rt.Delete("/customers/{id}", del, s.httpDelete)
	rt.Post("/customers/{id}/addresses", edit, s.httpAddAddress)
	rt.Patch("/customers/{id}/addresses/{address_id}", edit, s.httpUpdateAddress)
	rt.Delete("/customers/{id}/addresses/{address_id}", edit, s.httpDeleteAddress)
	rt.Post("/customers/{id}/addresses/{address_id}/default", edit, s.httpDefaultAddress)
	rt.Put("/customers/{id}/marketing", edit, s.httpMarketing)
	rt.Get("/customers/{id}/consents", view, s.httpConsents)
	rt.Post("/customers/{id}/send-invite", edit, s.httpSendInvite)
	rt.Get("/customers/{id}/duplicates", view, s.httpDuplicates)
	rt.Get("/customers/{id}/merge-preview", edit, s.httpMergePreview)
	rt.Post("/customers/{id}/merge", edit, s.httpMerge)
	rt.Get("/customers/{id}/orders", view, s.httpOrders)
	rt.Get("/customers/{id}/timeline", view, s.httpTimeline)
	rt.Post("/customers/{id}/comments", edit, s.httpAddComment)
	rt.Patch("/customers/{id}/comments/{comment_id}", edit, s.httpEditComment)
	rt.Delete("/customers/{id}/comments/{comment_id}", edit, s.httpDeleteComment)
	rt.Post("/customers/{id}/erase", del, s.httpErase)
	rt.Post("/customers/{id}/data-export", export, s.httpDataExport)

	rt.Get("/privacy-requests", view, s.httpPrivacyRequests)
	rt.Post("/privacy-requests/{id}/approve", edit, s.httpResolvePrivacy(true))
	rt.Post("/privacy-requests/{id}/cancel", edit, s.httpResolvePrivacy(false))
	rt.Get("/privacy-requests/{id}/download", export, s.httpPrivacyDownload)

	rt.Post("/customer-imports/preview", authz.Decl{Permission: authz.CustomersEdit, NoAudit: true, Why: "read-only preview"}, s.httpImportPreview)
	rt.Post("/customer-imports", edit, s.httpImport)
	rt.Post("/customer-exports", export, s.httpExport)
	rt.Get("/customer-exports/{id}/download", export, s.httpExportDownload)

	rt.Get("/segments", view, s.httpSegments)
	rt.Get("/segments/fields", view, s.httpSegmentFields)
	rt.Post("/segments/preview", authz.Decl{Permission: authz.CustomersView, NoAudit: true, Why: "read-only query preview"}, s.httpSegmentPreview)
	rt.Post("/segments", edit, s.httpCreateSegment)
	rt.Get("/segments/{id}", view, s.httpGetSegment)
	rt.Put("/segments/{id}", edit, s.httpUpdateSegment)
	rt.Delete("/segments/{id}", edit, s.httpDeleteSegment)

	rt.Get("/customer-settings", authz.Decl{AnyMember: true}, s.httpSettings)
	rt.Patch("/customer-settings", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdateSettings)
	rt.Get("/address-schemas", authz.Decl{AnyMember: true}, s.httpRegionalSchemas)
	rt.Get("/address-schemas/{country}", authz.Decl{AnyMember: true}, s.httpAddressSchema)
}

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	v, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return v, errs.NotFound("not_found", "Not found.")
	}
	return v, nil
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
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
	var in T
	err := httpx.DecodeJSON(w, r, &in, 1<<20)
	return in, err
}

func timeParam(q map[string][]string, name string) (*time.Time, error) {
	v := ""
	if vals := q[name]; len(vals) > 0 {
		v = vals[0]
	}
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, errs.Invalid("invalid_"+name, name+" must be RFC 3339.")
	}
	return &t, nil
}

func filterFrom(r *http.Request) (Filter, error) {
	q := r.URL.Query()
	f := Filter{Query: q.Get("q"), Tag: q.Get("tag"), EmailMarketing: q.Get("email_marketing"), State: q.Get("state"),
		Sort: q.Get("sort"), After: q.Get("after")}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if v := q.Get("segment_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return f, errs.Invalid("invalid_segment_id", "segment_id must be a UUID.")
		}
		f.SegmentID = &id
	}
	if v := q.Get("ids"); v != "" {
		for _, p := range strings.Split(v, ",") {
			id, err := uuid.Parse(p)
			if err != nil {
				return f, errs.Invalid("invalid_ids", "ids must be UUIDs.")
			}
			f.IDs = append(f.IDs, id)
		}
	}
	var err error
	for name, dst := range map[string]**time.Time{"created_at_min": &f.CreatedMin, "created_at_max": &f.CreatedMax,
		"updated_at_min": &f.UpdatedMin, "updated_at_max": &f.UpdatedMax} {
		if *dst, err = timeParam(q, name); err != nil {
			return f, err
		}
	}
	return f, nil
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	f, err := filterFrom(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	list, info, err := s.List(r.Context(), f)
	respond(w, r, http.StatusOK, map[string]any{"data": list, "page_info": info}, err)
}

func (s *Service) httpCount(w http.ResponseWriter, r *http.Request) {
	f, err := filterFrom(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	n, err := s.Count(r.Context(), f)
	respond(w, r, http.StatusOK, map[string]int64{"count": n}, err)
}

func (s *Service) httpTags(w http.ResponseWriter, r *http.Request) {
	tags, err := s.Tags(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": tags}, err)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	in, err := decode[CustomerInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	c, err := s.Create(r.Context(), in)
	respond(w, r, http.StatusCreated, c, err)
}

// withID runs fn with the {id} path parameter.
func withID(name string, fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r, name)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		fn(w, r, id)
	}
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		c, err := s.Get(r.Context(), id)
		respond(w, r, http.StatusOK, c, err)
	})(w, r)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[CustomerInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		if in.Addresses != nil {
			respond(w, r, 0, nil, errs.Invalid("addresses_separate", "Change addresses with the addresses endpoints."))
			return
		}
		c, err := s.Update(r.Context(), id, in)
		respond(w, r, http.StatusOK, c, err)
	})(w, r)
}

func (s *Service) httpBulk(w http.ResponseWriter, r *http.Request) {
	in, err := decode[BulkInput](w, r)
	var out BulkResult
	if err == nil {
		out, err = s.Bulk(r.Context(), in)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.Delete(r.Context(), id))
	})(w, r)
}

func (s *Service) httpAddAddress(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[AddressInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		a, err := s.AddAddress(r.Context(), id, in)
		respond(w, r, http.StatusCreated, a, err)
	})(w, r)
}

func (s *Service) withAddress(fn func(w http.ResponseWriter, r *http.Request, id, addressID uuid.UUID)) http.HandlerFunc {
	return withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		aid, err := pathID(r, "address_id")
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		fn(w, r, id, aid)
	})
}

func (s *Service) httpUpdateAddress(w http.ResponseWriter, r *http.Request) {
	s.withAddress(func(w http.ResponseWriter, r *http.Request, id, aid uuid.UUID) {
		in, err := decode[AddressInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		a, err := s.UpdateAddress(r.Context(), id, aid, in)
		respond(w, r, http.StatusOK, a, err)
	})(w, r)
}

func (s *Service) httpDeleteAddress(w http.ResponseWriter, r *http.Request) {
	s.withAddress(func(w http.ResponseWriter, r *http.Request, id, aid uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteAddress(r.Context(), id, aid))
	})(w, r)
}

func (s *Service) httpDefaultAddress(w http.ResponseWriter, r *http.Request) {
	s.withAddress(func(w http.ResponseWriter, r *http.Request, id, aid uuid.UUID) {
		respond(w, r, 0, nil, s.SetDefaultAddress(r.Context(), id, aid))
	})(w, r)
}

func (s *Service) httpMarketing(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[struct {
			Email    *ConsentInput `json:"email"`
			SMS      *ConsentInput `json:"sms"`
			WhatsApp *ConsentInput `json:"whatsapp"`
		}](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		c, err := s.SetMarketing(r.Context(), id, in.Email, in.SMS, in.WhatsApp)
		respond(w, r, http.StatusOK, c, err)
	})(w, r)
}

func (s *Service) httpConsents(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		list, err := s.Consents(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})(w, r)
}

func (s *Service) httpSendInvite(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.SendInvite(r.Context(), id))
	})(w, r)
}

func (s *Service) httpDuplicates(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		list, err := s.Duplicates(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})(w, r)
}

func (s *Service) httpMergePreview(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		src, err := uuid.Parse(r.URL.Query().Get("source_id"))
		if err != nil {
			respond(w, r, 0, nil, errs.Invalid("invalid_source_id", "source_id must be a UUID."))
			return
		}
		p, err := s.PreviewMerge(r.Context(), id, src)
		respond(w, r, http.StatusOK, p, err)
	})(w, r)
}

func (s *Service) httpMerge(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[MergeInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		c, err := s.Merge(r.Context(), id, in)
		respond(w, r, http.StatusOK, c, err)
	})(w, r)
}

func (s *Service) httpOrders(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		_, err := s.Get(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]any{"data": []any{}, "page_info": PageInfo{}}, err) // module 13
	})(w, r)
}

func (s *Service) httpTimeline(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, info, err := s.Timeline(r.Context(), id, r.URL.Query().Get("after"), limit)
		respond(w, r, http.StatusOK, map[string]any{"data": list, "page_info": info}, err)
	})(w, r)
}

type commentInput struct {
	Body string `json:"body"`
}

func (s *Service) httpAddComment(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[commentInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		e, err := s.AddComment(r.Context(), id, in.Body)
		respond(w, r, http.StatusCreated, e, err)
	})(w, r)
}

func (s *Service) withComment(fn func(w http.ResponseWriter, r *http.Request, id, commentID uuid.UUID)) http.HandlerFunc {
	return withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		cid, err := pathID(r, "comment_id")
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		fn(w, r, id, cid)
	})
}

func (s *Service) httpEditComment(w http.ResponseWriter, r *http.Request) {
	s.withComment(func(w http.ResponseWriter, r *http.Request, id, cid uuid.UUID) {
		in, err := decode[commentInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		e, err := s.EditComment(r.Context(), id, cid, in.Body)
		respond(w, r, http.StatusOK, e, err)
	})(w, r)
}

func (s *Service) httpDeleteComment(w http.ResponseWriter, r *http.Request) {
	s.withComment(func(w http.ResponseWriter, r *http.Request, id, cid uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteComment(r.Context(), id, cid))
	})(w, r)
}

func (s *Service) httpErase(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.Erase(r.Context(), id))
	})(w, r)
}

func (s *Service) httpDataExport(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		p, err := s.RequestExport(r.Context(), id)
		respond(w, r, http.StatusAccepted, p, err)
	})(w, r)
}

func (s *Service) httpPrivacyRequests(w http.ResponseWriter, r *http.Request) {
	var cid *uuid.UUID
	if v := r.URL.Query().Get("customer_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			respond(w, r, 0, nil, errs.Invalid("invalid_customer_id", "customer_id must be a UUID."))
			return
		}
		cid = &id
	}
	list, err := s.PrivacyRequests(r.Context(), r.URL.Query().Get("status"), cid)
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpResolvePrivacy(approve bool) http.HandlerFunc {
	return withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		p, err := s.ResolvePrivacyRequest(r.Context(), id, approve)
		respond(w, r, http.StatusOK, p, err)
	})
}

func (s *Service) httpPrivacyDownload(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		u, err := s.PrivacyFileURL(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]string{"url": u}, err)
	})(w, r)
}

func (s *Service) httpImportPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ImportInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.PreviewImport(r.Context(), in.AssetID)
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpImport(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ImportInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	id, err := s.StartImport(r.Context(), in)
	respond(w, r, http.StatusAccepted, map[string]any{"job_id": id}, err)
}

func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ExportInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	id, err := s.StartExport(r.Context(), in)
	respond(w, r, http.StatusAccepted, map[string]any{"job_id": id}, err)
}

func (s *Service) httpExportDownload(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		u, err := s.FileURL(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]string{"url": u}, err)
	})(w, r)
}

func (s *Service) httpSegments(w http.ResponseWriter, r *http.Request) {
	list, err := s.Segments(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpSegmentFields(w http.ResponseWriter, r *http.Request) {
	list, err := s.SegmentFields(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpSegmentPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Query string `json:"query"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.PreviewSegment(r.Context(), in.Query)
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpCreateSegment(w http.ResponseWriter, r *http.Request) {
	in, err := decode[SegmentInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	g, err := s.CreateSegment(r.Context(), in)
	respond(w, r, http.StatusCreated, g, err)
}

func (s *Service) httpGetSegment(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		g, err := s.GetSegment(r.Context(), id)
		respond(w, r, http.StatusOK, g, err)
	})(w, r)
}

func (s *Service) httpUpdateSegment(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[SegmentInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		g, err := s.UpdateSegment(r.Context(), id, in)
		respond(w, r, http.StatusOK, g, err)
	})(w, r)
}

func (s *Service) httpDeleteSegment(w http.ResponseWriter, r *http.Request) {
	withID("id", func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteSegment(r.Context(), id))
	})(w, r)
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	c, err := s.AccountSettings(r.Context())
	respond(w, r, http.StatusOK, c, err)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	in, err := decode[AccountSettings](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	c, err := s.UpdateAccountSettings(r.Context(), in)
	respond(w, r, http.StatusOK, c, err)
}

// httpAddressSchema is a country's address form for the admin: with every
// regional field (optional), so staff can see and correct what a buyer gave.
func (s *Service) httpAddressSchema(w http.ResponseWriter, r *http.Request) {
	respond(w, r, http.StatusOK, address.SchemaFor(chi.URLParam(r, "country")).WithAllRegional(), nil)
}

// httpRegionalSchemas lists the countries with regional fields of their own,
// then "*" (every other country), for Settings > Checkout.
func (s *Service) httpRegionalSchemas(w http.ResponseWriter, r *http.Request) {
	countries := append(address.RegionalCountries(), "*")
	out := make([]address.Schema, 0, len(countries))
	for _, c := range countries {
		out = append(out, address.SchemaFor(c))
	}
	respond(w, r, http.StatusOK, map[string]any{"data": out}, nil)
}
