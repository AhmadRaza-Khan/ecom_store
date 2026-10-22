package catalog

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

func (s *Service) StoreRoutes(rt *authz.Router) {
	view, edit, del := authz.Decl{Permission: authz.ProductsView}, authz.Decl{Permission: authz.ProductsEdit}, authz.Decl{Permission: authz.ProductsDelete}
	rt.Get("/products", view, s.httpList)
	rt.Get("/products/facets", view, s.httpFacets)
	rt.Get("/products/count", view, s.httpCount)
	rt.Post("/products", edit, s.httpCreate)
	rt.Post("/products/bulk", edit, s.httpBulk)
	rt.Get("/products/{id}", view, s.httpGet)
	rt.Put("/products/{id}", edit, s.httpUpdate)
	rt.Delete("/products/{id}", del, s.httpDelete)
	rt.Post("/products/{id}/duplicate", edit, s.httpDuplicate)
	rt.Get("/products/{id}/variants", view, s.httpVariants)
	rt.Post("/products/{id}/variants", edit, s.httpAddVariant)
	rt.Delete("/products/{id}/variants/{variant_id}", edit, s.httpDeleteVariant)
	rt.Get("/variants/{id}", view, s.httpGetVariant)
	rt.Put("/variants/{id}", edit, s.httpUpdateVariant)
	s.imageRoutes(rt, view, edit)
	s.resourceMetafieldRoutes(rt)
	rt.Post("/products/{id}/media", edit, s.httpAttachMedia)
	rt.Put("/products/{id}/media/order", edit, s.httpReorderMedia)
	rt.Patch("/products/{id}/media/{media_id}", edit, s.httpUpdateMedia)
	rt.Delete("/products/{id}/media/{media_id}", edit, s.httpRemoveMedia)

	rt.Get("/collections", view, s.httpListCollections)
	rt.Get("/collections/count", view, s.httpCountCollections)
	rt.Post("/collections", edit, s.httpCreateCollection)
	rt.Get("/collections/{id}", view, s.httpGetCollection)
	rt.Put("/collections/{id}", edit, s.httpUpdateCollection)
	rt.Delete("/collections/{id}", edit, s.httpDeleteCollection)
	rt.Get("/collections/{id}/products", view, s.httpCollectionProducts)
	rt.Post("/collections/{id}/products", edit, s.httpCollectionAdd)
	rt.Post("/collections/{id}/products/remove", edit, s.httpCollectionRemove)
	rt.Put("/collections/{id}/products/order", edit, s.httpCollectionOrder)

	rt.Get("/metafield-definitions", view, s.httpListDefinitions)
	rt.Post("/metafield-definitions", authz.Decl{Permission: authz.SettingsGeneral}, s.httpCreateDefinition)
	rt.Patch("/metafield-definitions/{id}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdateDefinition)
	rt.Delete("/metafield-definitions/{id}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpDeleteDefinition)
	rt.Get("/metafields", authz.Decl{AnyMember: true}, s.httpMetafields) // owner-specific check in the service
	rt.Put("/metafields", authz.Decl{AnyMember: true}, s.httpSetMetafields)

	content := authz.Decl{Permission: authz.OnlineContent}
	rt.Get("/metaobject-definitions", content, s.httpListMODefs)
	rt.Post("/metaobject-definitions", authz.Decl{Permission: authz.SettingsGeneral}, s.httpCreateMODef)
	rt.Put("/metaobject-definitions/{id}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdateMODef)
	rt.Delete("/metaobject-definitions/{id}", authz.Decl{Permission: authz.SettingsGeneral}, s.httpDeleteMODef)
	rt.Get("/metaobjects", content, s.httpListMetaobjects)
	rt.Post("/metaobjects", content, s.httpCreateMetaobject)
	rt.Get("/metaobjects/{id}", content, s.httpGetMetaobject)
	rt.Put("/metaobjects/{id}", content, s.httpUpdateMetaobject)
	rt.Delete("/metaobjects/{id}", content, s.httpDeleteMetaobject)

	rt.Post("/product-imports/preview", authz.Decl{Permission: authz.ProductsEdit, NoAudit: true, Why: "read-only preview"}, s.httpImportPreview)
	rt.Post("/product-imports", edit, s.httpImport)
	rt.Get("/product-imports/{id}/errors", edit, s.httpJobFile("errors_file"))
	rt.Post("/product-exports", view, s.httpExport)
	rt.Get("/product-exports/{id}/download", view, s.httpJobFile("file"))

	rt.Get("/taxonomy", view, s.httpTaxonomy)
	rt.Get("/taxonomy/{id}", view, s.httpCategory)
}

func id(r *http.Request, name string) (uuid.UUID, error) {
	v, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return v, errs.NotFound("not_found", "Not found.")
	}
	return v, nil
}

// respond writes v (or err) — every handler ends here.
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
	err := httpx.DecodeJSON(w, r, &in, 4<<20) // products with 2,000 variants
	return in, err
}

func page(data any, info PageInfo) map[string]any {
	return map[string]any{"data": data, "page_info": info}
}

// ---------- products ----------

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	f, err := productFilterFrom(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	list, info, err := s.ListProducts(r.Context(), f)
	respond(w, r, http.StatusOK, page(list, info), err)
}

func (s *Service) httpCount(w http.ResponseWriter, r *http.Request) {
	f, err := productFilterFrom(r)
	var n int64
	if err == nil {
		n, err = s.CountProducts(r.Context(), f)
	}
	respond(w, r, http.StatusOK, map[string]int64{"count": n}, err)
}

// productFilterFrom reads the product list's filters (the list and its count).
func productFilterFrom(r *http.Request) (ProductFilter, error) {
	q := r.URL.Query()
	f := ProductFilter{Vendor: q.Get("vendor"), ProductType: q.Get("product_type"), Tag: q.Get("tag"), Query: q.Get("q"),
		Sort: q.Get("sort"), After: q.Get("after")}
	if v := q.Get("status"); v != "" {
		f.Status = strings.Split(v, ",")
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	if v := q.Get("collection_id"); v != "" {
		cid, err := uuid.Parse(v)
		if err != nil {
			return f, errs.Invalid("invalid_collection_id", "collection_id must be a UUID.")
		}
		f.CollectionID = &cid
	}
	if v := q.Get("updated_at_min"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return f, errs.Invalid("invalid_updated_at_min", "updated_at_min must be RFC 3339.")
		}
		f.UpdatedMin = &t
	}
	if v := q.Get("ids"); v != "" {
		for _, p := range strings.Split(v, ",") {
			pid, err := uuid.Parse(p)
			if err != nil {
				return f, errs.Invalid("invalid_ids", "ids must be UUIDs.")
			}
			f.IDs = append(f.IDs, pid)
		}
	}
	return f, nil
}

func (s *Service) httpFacets(w http.ResponseWriter, r *http.Request) {
	f, err := s.ProductFacets(r.Context())
	respond(w, r, http.StatusOK, f, err)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ProductInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	p, err := s.Create(r.Context(), in)
	respond(w, r, http.StatusCreated, p, err)
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var p Product
	if err == nil {
		p, err = s.Get(r.Context(), pid)
	}
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[ProductInput](w, r)
	var p Product
	if err == nil {
		p, err = s.Update(r.Context(), pid, in)
	}
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpDelete(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err == nil {
		err = s.Delete(r.Context(), pid)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpDuplicate(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[DuplicateInput](w, r)
	var p Product
	if err == nil {
		p, err = s.Duplicate(r.Context(), pid, in)
	}
	respond(w, r, http.StatusCreated, p, err)
}

func (s *Service) httpVariants(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var p Product
	if err == nil {
		p, err = s.Get(r.Context(), pid)
	}
	respond(w, r, http.StatusOK, map[string]any{"data": p.Variants}, err)
}

func (s *Service) httpGetVariant(w http.ResponseWriter, r *http.Request) {
	vid, err := id(r, "id")
	var v VariantWithProduct
	if err == nil {
		v, err = s.GetVariant(r.Context(), vid)
	}
	respond(w, r, http.StatusOK, v, err)
}

func (s *Service) httpUpdateVariant(w http.ResponseWriter, r *http.Request) {
	vid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[VariantPatch](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.UpdateVariant(r.Context(), vid, in)
	respond(w, r, http.StatusOK, v, err)
}

func (s *Service) httpAddVariant(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[VariantInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.AddVariant(r.Context(), pid, in)
	respond(w, r, http.StatusCreated, v, err)
}

func (s *Service) httpDeleteVariant(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var vid uuid.UUID
	if err == nil {
		vid, err = id(r, "variant_id")
	}
	if err == nil {
		err = s.DeleteVariant(r.Context(), pid, vid)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpBulk(w http.ResponseWriter, r *http.Request) {
	in, err := decode[BulkInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	res, err := s.Bulk(r.Context(), in)
	status := http.StatusOK
	if res.JobID != nil {
		status = http.StatusAccepted
	}
	respond(w, r, status, res, err)
}

func (s *Service) httpAttachMedia(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[MediaInput](w, r)
	var m MediaView
	if err == nil {
		m, err = s.AttachMedia(r.Context(), pid, in)
	}
	respond(w, r, http.StatusCreated, m, err)
}

func (s *Service) httpReorderMedia(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		IDs []uuid.UUID `json:"ids"`
	}](w, r)
	if err == nil {
		err = s.ReorderMedia(r.Context(), pid, in.IDs)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpUpdateMedia(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	mid, err2 := id(r, "media_id")
	if err == nil {
		err = err2
	}
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Alt string `json:"alt"`
	}](w, r)
	if err == nil {
		err = s.UpdateMedia(r.Context(), pid, mid, in.Alt)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpRemoveMedia(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	mid, err2 := id(r, "media_id")
	if err == nil {
		err = err2
	}
	if err == nil {
		err = s.RemoveMedia(r.Context(), pid, mid)
	}
	respond(w, r, 0, nil, err)
}

// ---------- collections ----------

func (s *Service) httpListCollections(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, info, err := s.ListCollections(r.Context(), CollectionFilter{Query: q.Get("q"), Kind: q.Get("kind"), Limit: limit, After: q.Get("after")})
	respond(w, r, http.StatusOK, page(list, info), err)
}

func (s *Service) httpCountCollections(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	n, err := s.CountCollections(r.Context(), CollectionFilter{Query: q.Get("q"), Kind: q.Get("kind")})
	respond(w, r, http.StatusOK, map[string]int64{"count": n}, err)
}

func (s *Service) httpCreateCollection(w http.ResponseWriter, r *http.Request) {
	in, err := decode[CollectionInput](w, r)
	var c Collection
	if err == nil {
		c, err = s.CreateCollection(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, c, err)
}

func (s *Service) httpGetCollection(w http.ResponseWriter, r *http.Request) {
	cid, err := id(r, "id")
	var c Collection
	if err == nil {
		c, err = s.GetCollection(r.Context(), cid)
	}
	respond(w, r, http.StatusOK, c, err)
}

func (s *Service) httpUpdateCollection(w http.ResponseWriter, r *http.Request) {
	cid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[CollectionInput](w, r)
	var c Collection
	if err == nil {
		c, err = s.UpdateCollection(r.Context(), cid, in)
	}
	respond(w, r, http.StatusOK, c, err)
}

func (s *Service) httpDeleteCollection(w http.ResponseWriter, r *http.Request) {
	cid, err := id(r, "id")
	if err == nil {
		err = s.DeleteCollection(r.Context(), cid)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpCollectionProducts(w http.ResponseWriter, r *http.Request) {
	cid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	list, more, err := s.CollectionProducts(r.Context(), cid, limit, offset)
	respond(w, r, http.StatusOK, map[string]any{"data": list, "has_more": more}, err)
}

type idsBody struct {
	IDs []uuid.UUID `json:"ids"`
}

func (s *Service) collectionIDs(w http.ResponseWriter, r *http.Request, fn func(context.Context, uuid.UUID, []uuid.UUID) error) {
	cid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[idsBody](w, r)
	if err == nil {
		err = fn(r.Context(), cid, in.IDs)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpCollectionAdd(w http.ResponseWriter, r *http.Request) {
	s.collectionIDs(w, r, s.AddToCollection)
}

func (s *Service) httpCollectionRemove(w http.ResponseWriter, r *http.Request) {
	s.collectionIDs(w, r, s.RemoveFromCollection)
}

func (s *Service) httpCollectionOrder(w http.ResponseWriter, r *http.Request) {
	s.collectionIDs(w, r, s.ReorderCollection)
}

// ---------- metafields ----------

func (s *Service) httpListDefinitions(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListDefinitions(r.Context(), r.URL.Query().Get("owner_type"))
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateDefinition(w http.ResponseWriter, r *http.Request) {
	in, err := decode[DefinitionInput](w, r)
	var d Definition
	if err == nil {
		d, err = s.CreateDefinition(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, d, err)
}

func (s *Service) httpUpdateDefinition(w http.ResponseWriter, r *http.Request) {
	did, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[DefinitionInput](w, r)
	var d Definition
	if err == nil {
		d, err = s.UpdateDefinition(r.Context(), did, in)
	}
	respond(w, r, http.StatusOK, d, err)
}

func (s *Service) httpDeleteDefinition(w http.ResponseWriter, r *http.Request) {
	did, err := id(r, "id")
	if err == nil {
		err = s.DeleteDefinition(r.Context(), did, r.URL.Query().Get("delete_values") == "true")
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpMetafields(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	oid, err := uuid.Parse(q.Get("owner_id"))
	if err != nil {
		respond(w, r, 0, nil, errs.Invalid("invalid_owner_id", "owner_id must be a UUID."))
		return
	}
	list, err := s.Metafields(r.Context(), q.Get("owner_type"), oid)
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpSetMetafields(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		OwnerType  string           `json:"owner_type"`
		OwnerID    uuid.UUID        `json:"owner_id"`
		Metafields []MetafieldInput `json:"metafields"`
	}](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	list, err := s.SetMetafields(r.Context(), in.OwnerType, in.OwnerID, in.Metafields)
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

// ---------- metaobjects ----------

func (s *Service) httpListMODefs(w http.ResponseWriter, r *http.Request) {
	list, err := s.ListMetaobjectDefinitions(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCreateMODef(w http.ResponseWriter, r *http.Request) {
	in, err := decode[MetaobjectDefinitionInput](w, r)
	var d MetaobjectDefinition
	if err == nil {
		d, err = s.CreateMetaobjectDefinition(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, d, err)
}

func (s *Service) httpUpdateMODef(w http.ResponseWriter, r *http.Request) {
	did, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[MetaobjectDefinitionInput](w, r)
	var d MetaobjectDefinition
	if err == nil {
		d, err = s.UpdateMetaobjectDefinition(r.Context(), did, in)
	}
	respond(w, r, http.StatusOK, d, err)
}

func (s *Service) httpDeleteMODef(w http.ResponseWriter, r *http.Request) {
	did, err := id(r, "id")
	if err == nil {
		err = s.DeleteMetaobjectDefinition(r.Context(), did)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpListMetaobjects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, info, err := s.ListMetaobjects(r.Context(), q.Get("type"), limit, q.Get("after"))
	respond(w, r, http.StatusOK, page(list, info), err)
}

func (s *Service) httpCreateMetaobject(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Type string `json:"type"`
		MetaobjectInput
	}](w, r)
	var m Metaobject
	if err == nil {
		m, err = s.CreateMetaobject(r.Context(), in.Type, in.MetaobjectInput)
	}
	respond(w, r, http.StatusCreated, m, err)
}

func (s *Service) httpGetMetaobject(w http.ResponseWriter, r *http.Request) {
	mid, err := id(r, "id")
	var m Metaobject
	if err == nil {
		m, err = s.GetMetaobject(r.Context(), mid)
	}
	respond(w, r, http.StatusOK, m, err)
}

func (s *Service) httpUpdateMetaobject(w http.ResponseWriter, r *http.Request) {
	mid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[MetaobjectInput](w, r)
	var m Metaobject
	if err == nil {
		m, err = s.UpdateMetaobject(r.Context(), mid, in)
	}
	respond(w, r, http.StatusOK, m, err)
}

func (s *Service) httpDeleteMetaobject(w http.ResponseWriter, r *http.Request) {
	mid, err := id(r, "id")
	if err == nil {
		err = s.DeleteMetaobject(r.Context(), mid)
	}
	respond(w, r, 0, nil, err)
}

// ---------- taxonomy ----------

func (s *Service) httpTaxonomy(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.Taxonomy(r.Context(), q.Get("q"), q.Get("parent"), q.Get("locale"))
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpCategory(w http.ResponseWriter, r *http.Request) {
	c, err := s.Category(r.Context(), chi.URLParam(r, "id"), r.URL.Query().Get("locale"))
	respond(w, r, http.StatusOK, c, err)
}

// ---------- import / export ----------

func (s *Service) httpImportPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		AssetID uuid.UUID `json:"asset_id"`
	}](w, r)
	var p ImportPreview
	if err == nil {
		p, err = s.PreviewImport(r.Context(), in.AssetID)
	}
	respond(w, r, http.StatusOK, p, err)
}

func (s *Service) httpImport(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ImportInput](w, r)
	var jobID uuid.UUID
	if err == nil {
		jobID, err = s.StartImport(r.Context(), in)
	}
	respond(w, r, http.StatusAccepted, map[string]any{"job_id": jobID}, err)
}

func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ExportInput](w, r)
	var jobID uuid.UUID
	if err == nil {
		jobID, err = s.StartExport(r.Context(), in)
	}
	respond(w, r, http.StatusAccepted, map[string]any{"job_id": jobID}, err)
}

func (s *Service) httpJobFile(which string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		jid, err := id(r, "id")
		var u string
		if err == nil {
			u, err = s.FileURL(r.Context(), jid, which)
		}
		respond(w, r, http.StatusOK, map[string]string{"url": u}, err)
	}
}
