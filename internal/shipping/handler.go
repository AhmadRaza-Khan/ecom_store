package shipping

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// StoreRoutes mounts /admin/v1/stores/{store_id}/shipping/* (Settings >
// Shipping and delivery).
func (s *Service) StoreRoutes(rt *authz.Router) {
	ship := authz.Decl{Permission: authz.SettingsShipping}
	rt.Get("/shipping/profiles", ship, s.httpProfiles)
	rt.Post("/shipping/profiles", ship, s.httpCreateProfile)
	rt.Get("/shipping/profiles/{id}", ship, s.httpProfile)
	rt.Put("/shipping/profiles/{id}", ship, s.httpUpdateProfile)
	rt.Delete("/shipping/profiles/{id}", ship, s.httpDeleteProfile)
	rt.Get("/shipping/profiles/{id}/products", ship, s.httpProfileProducts)
	rt.Post("/shipping/profiles/{id}/products", ship, s.httpChangeProducts(false))
	rt.Post("/shipping/profiles/{id}/products/remove", ship, s.httpChangeProducts(true))

	rt.Get("/shipping/local-delivery", ship, s.httpLocalDeliveryList)
	rt.Get("/shipping/local-delivery/{id}", ship, s.httpLocalDelivery)
	rt.Put("/shipping/local-delivery/{id}", ship, s.httpUpdateLocalDelivery)
	rt.Get("/shipping/local-delivery/{id}/slots", ship, s.httpSlots)
	rt.Get("/shipping/pickup", ship, s.httpPickupList)
	rt.Put("/shipping/pickup/{id}", ship, s.httpUpdatePickup)

	rt.Get("/shipping/packages", ship, s.httpPackages)
	rt.Post("/shipping/packages", ship, s.httpSavePackage(false))
	rt.Put("/shipping/packages/{id}", ship, s.httpSavePackage(true))
	rt.Delete("/shipping/packages/{id}", ship, s.httpDeletePackage)

	rt.Post("/shipping/rates/preview", authz.Decl{Permission: authz.SettingsShipping, NoAudit: true, Why: "read-only calculation"}, s.httpPreview)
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

func withID(fn func(w http.ResponseWriter, r *http.Request, id uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.Parse(chi.URLParam(r, "id"))
		if err != nil {
			respond(w, r, 0, nil, errs.NotFound("not_found", "Not found."))
			return
		}
		fn(w, r, id)
	}
}

func (s *Service) httpProfiles(w http.ResponseWriter, r *http.Request) {
	out, err := s.Profiles(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpCreateProfile(w http.ResponseWriter, r *http.Request) {
	in, err := decode[CreateProfileInput](w, r)
	var out ProfileView
	if err == nil {
		out, err = s.CreateProfile(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpProfile(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.Profile(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})(w, r)
}

func (s *Service) httpUpdateProfile(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[ProfileInput](w, r)
		var out ProfileView
		if err == nil {
			out, err = s.UpdateProfile(r.Context(), id, in)
		}
		respond(w, r, http.StatusOK, out, err)
	})(w, r)
}

func (s *Service) httpDeleteProfile(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteProfile(r.Context(), id))
	})(w, r)
}

func (s *Service) httpProfileProducts(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		out, err := s.ProfileProducts(r.Context(), id, r.URL.Query().Get("q"), limit)
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})(w, r)
}

func (s *Service) httpChangeProducts(remove bool) http.HandlerFunc {
	return withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[MembershipInput](w, r)
		var n int
		if err == nil {
			n, err = s.ChangeProducts(r.Context(), id, in, remove)
		}
		respond(w, r, http.StatusOK, map[string]any{"variants": n}, err)
	})
}

func (s *Service) httpLocalDeliveryList(w http.ResponseWriter, r *http.Request) {
	out, err := s.LocalDeliveryList(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpLocalDelivery(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.LocalDelivery(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})(w, r)
}

func (s *Service) httpUpdateLocalDelivery(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[LocalDeliveryInput](w, r)
		var out LocalDeliveryView
		if err == nil {
			out, err = s.UpdateLocalDelivery(r.Context(), id, in)
		}
		respond(w, r, http.StatusOK, out, err)
	})(w, r)
}

func (s *Service) httpSlots(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		out, err := s.Slots(r.Context(), id)
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})(w, r)
}

func (s *Service) httpPickupList(w http.ResponseWriter, r *http.Request) {
	out, err := s.PickupList(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpUpdatePickup(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[inventory.PickupInput](w, r)
		var out PickupView
		if err == nil {
			out, err = s.UpdatePickup(r.Context(), id, in)
		}
		respond(w, r, http.StatusOK, out, err)
	})(w, r)
}

func (s *Service) httpPackages(w http.ResponseWriter, r *http.Request) {
	out, err := s.Packages(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpSavePackage(update bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var id *uuid.UUID
		if update {
			v, err := uuid.Parse(chi.URLParam(r, "id"))
			if err != nil {
				respond(w, r, 0, nil, ErrPackageNotFound)
				return
			}
			id = &v
		}
		in, err := decode[PackageInput](w, r)
		var out Package
		if err == nil {
			out, err = s.SavePackage(r.Context(), id, in)
		}
		status := http.StatusCreated
		if update {
			status = http.StatusOK
		}
		respond(w, r, status, out, err)
	}
}

func (s *Service) httpDeletePackage(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeletePackage(r.Context(), id))
	})(w, r)
}

func (s *Service) httpPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[PreviewInput](w, r)
	var out Preview
	if err == nil {
		out, err = s.Preview(r.Context(), in)
	}
	respond(w, r, http.StatusOK, out, err)
}
