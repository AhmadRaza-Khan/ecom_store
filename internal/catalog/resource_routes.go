package catalog

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Images and metafields per resource, as the standard Admin API has them:
// /products/{id}/images and /{resource}/{id}/metafields.

var errMetafieldNotFound = errs.NotFound("metafield_not_found", "Metafield not found.")

func (s *Service) imageRoutes(rt *authz.Router, view, edit authz.Decl) {
	rt.Get("/products/{id}/images", view, s.httpImages)
	rt.Post("/products/{id}/images", edit, s.httpAddImage)
	rt.Get("/products/{id}/images/{image_id}", view, s.httpImage)
	rt.Put("/products/{id}/images/{image_id}", edit, s.httpUpdateImage)
	rt.Delete("/products/{id}/images/{image_id}", edit, s.httpDeleteImage)
}

func (s *Service) resourceMetafieldRoutes(rt *authz.Router) {
	for _, r := range []struct {
		path, owner string
		view, edit  authz.Permission
	}{
		{"/products/{id}/metafields", "product", authz.ProductsView, authz.ProductsEdit},
		{"/variants/{id}/metafields", "variant", authz.ProductsView, authz.ProductsEdit},
		{"/collections/{id}/metafields", "collection", authz.ProductsView, authz.ProductsEdit},
		{"/customers/{id}/metafields", "customer", authz.CustomersView, authz.CustomersEdit},
	} {
		owner := r.owner
		view, edit := authz.Decl{Permission: r.view}, authz.Decl{Permission: r.edit}
		rt.Get(r.path, view, func(w http.ResponseWriter, req *http.Request) {
			oid, err := id(req, "id")
			var list []Metafield
			if err == nil {
				list, err = s.Metafields(req.Context(), owner, oid)
			}
			respond(w, req, http.StatusOK, map[string]any{"data": list}, err)
		})
		rt.Post(r.path, edit, func(w http.ResponseWriter, req *http.Request) {
			oid, err := id(req, "id")
			if err != nil {
				respond(w, req, 0, nil, err)
				return
			}
			in, err := decode[MetafieldInput](w, req)
			if err != nil {
				respond(w, req, 0, nil, err)
				return
			}
			m, err := s.setOne(req, owner, oid, in)
			respond(w, req, http.StatusCreated, m, err)
		})
		rt.Put(r.path+"/{metafield_id}", edit, func(w http.ResponseWriter, req *http.Request) {
			oid, cur, err := s.metafieldFrom(req, owner)
			if err != nil {
				respond(w, req, 0, nil, err)
				return
			}
			in, err := decode[struct {
				Type  string          `json:"type"`
				Value json.RawMessage `json:"value"`
			}](w, req)
			if err != nil {
				respond(w, req, 0, nil, err)
				return
			}
			m, err := s.setOne(req, owner, oid, MetafieldInput{Namespace: cur.Namespace, Key: cur.Key, Type: cmpOr(in.Type, cur.Type), Value: in.Value})
			respond(w, req, http.StatusOK, m, err)
		})
		rt.Delete(r.path+"/{metafield_id}", edit, func(w http.ResponseWriter, req *http.Request) {
			oid, cur, err := s.metafieldFrom(req, owner)
			if err == nil {
				_, err = s.SetMetafields(req.Context(), owner, oid, []MetafieldInput{{Namespace: cur.Namespace, Key: cur.Key}})
			}
			respond(w, req, 0, nil, err)
		})
	}
}

// setOne sets one metafield and returns it.
func (s *Service) setOne(req *http.Request, owner string, oid uuid.UUID, in MetafieldInput) (Metafield, error) {
	list, err := s.SetMetafields(req.Context(), owner, oid, []MetafieldInput{in})
	if err != nil {
		return Metafield{}, err
	}
	for _, m := range list {
		if m.Namespace == in.Namespace && m.Key == in.Key {
			return m, nil
		}
	}
	return Metafield{}, errMetafieldNotFound
}

// metafieldFrom reads {id} and {metafield_id} and finds the metafield.
func (s *Service) metafieldFrom(req *http.Request, owner string) (uuid.UUID, Metafield, error) {
	oid, err := id(req, "id")
	if err != nil {
		return oid, Metafield{}, err
	}
	mid, err := uuid.Parse(chi.URLParam(req, "metafield_id"))
	if err != nil {
		return oid, Metafield{}, errMetafieldNotFound
	}
	list, err := s.Metafields(req.Context(), owner, oid)
	if err != nil {
		return oid, Metafield{}, err
	}
	for _, m := range list {
		if m.ID == mid {
			return oid, m, nil
		}
	}
	return oid, Metafield{}, errMetafieldNotFound
}

func (s *Service) httpImages(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var list []ImageView
	if err == nil {
		list, err = s.Images(r.Context(), pid)
	}
	respond(w, r, http.StatusOK, map[string]any{"data": list}, err)
}

func (s *Service) httpImage(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var iid uuid.UUID
	if err == nil {
		iid, err = id(r, "image_id")
	}
	var im ImageView
	if err == nil {
		im, err = s.Image(r.Context(), pid, iid)
	}
	respond(w, r, http.StatusOK, im, err)
}

func (s *Service) httpAddImage(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[ImageInput](w, r)
	var im ImageView
	if err == nil {
		im, err = s.AddImage(r.Context(), pid, in)
	}
	respond(w, r, http.StatusCreated, im, err)
}

func (s *Service) httpUpdateImage(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var iid uuid.UUID
	if err == nil {
		iid, err = id(r, "image_id")
	}
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[ImagePatch](w, r)
	var im ImageView
	if err == nil {
		im, err = s.UpdateImage(r.Context(), pid, iid, in)
	}
	respond(w, r, http.StatusOK, im, err)
}

func (s *Service) httpDeleteImage(w http.ResponseWriter, r *http.Request) {
	pid, err := id(r, "id")
	var iid uuid.UUID
	if err == nil {
		iid, err = id(r, "image_id")
	}
	if err == nil {
		err = s.RemoveMedia(r.Context(), pid, iid)
	}
	respond(w, r, 0, nil, err)
}
