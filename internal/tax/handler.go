package tax

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
)

// StoreRoutes mounts /admin/v1/stores/{store_id}/tax/*.
func (s *Service) StoreRoutes(rt *authz.Router) {
	taxes := authz.Decl{Permission: authz.SettingsTaxes}
	rt.Get("/tax/settings", taxes, s.httpSettings)
	rt.Patch("/tax/settings", taxes, s.httpUpdateSettings)
	rt.Get("/tax/countries", taxes, s.httpCountries)
	rt.Get("/tax/rates", authz.Decl{AnyMember: true}, s.httpRates)
	rt.Get("/tax/registrations", taxes, s.httpRegistrations)
	rt.Post("/tax/registrations", taxes, s.httpCreateRegistration)
	rt.Patch("/tax/registrations/{id}", taxes, s.httpUpdateRegistration)
	rt.Delete("/tax/registrations/{id}", taxes, s.httpDeleteRegistration)
	rt.Get("/tax/overrides", taxes, s.httpOverrides)
	rt.Post("/tax/overrides", taxes, s.httpCreateOverride)
	rt.Patch("/tax/overrides/{id}", taxes, s.httpUpdateOverride)
	rt.Delete("/tax/overrides/{id}", taxes, s.httpDeleteOverride)
	rt.Post("/tax/preview", authz.Decl{Permission: authz.SettingsTaxes, NoAudit: true, Why: "read-only calculation"}, s.httpPreview)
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
	err := httpx.DecodeJSON(w, r, &in, 1<<20)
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

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	v, err := s.Settings(r.Context())
	respond(w, r, http.StatusOK, v, err)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	in, err := decode[SettingsView](w, r)
	if err == nil {
		in, err = s.UpdateSettings(r.Context(), in)
	}
	respond(w, r, http.StatusOK, in, err)
}

func (s *Service) httpCountries(w http.ResponseWriter, r *http.Request) {
	v, err := s.Countries(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": v}, err)
}

func (s *Service) httpRates(w http.ResponseWriter, r *http.Request) {
	v, err := s.Rates(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": v}, err)
}

func (s *Service) httpRegistrations(w http.ResponseWriter, r *http.Request) {
	v, err := s.Registrations(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": v}, err)
}

func (s *Service) httpCreateRegistration(w http.ResponseWriter, r *http.Request) {
	in, err := decode[RegistrationInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.CreateRegistration(r.Context(), in)
	respond(w, r, http.StatusCreated, v, err)
}

func (s *Service) httpUpdateRegistration(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[RegistrationInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		v, err := s.UpdateRegistration(r.Context(), id, in)
		respond(w, r, http.StatusOK, v, err)
	})(w, r)
}

func (s *Service) httpDeleteRegistration(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteRegistration(r.Context(), id))
	})(w, r)
}

func (s *Service) httpOverrides(w http.ResponseWriter, r *http.Request) {
	v, err := s.Overrides(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": v}, err)
}

func (s *Service) httpCreateOverride(w http.ResponseWriter, r *http.Request) {
	in, err := decode[OverrideInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.CreateOverride(r.Context(), in)
	respond(w, r, http.StatusCreated, v, err)
}

func (s *Service) httpUpdateOverride(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		in, err := decode[OverrideInput](w, r)
		if err != nil {
			respond(w, r, 0, nil, err)
			return
		}
		v, err := s.UpdateOverride(r.Context(), id, in)
		respond(w, r, http.StatusOK, v, err)
	})(w, r)
}

func (s *Service) httpDeleteOverride(w http.ResponseWriter, r *http.Request) {
	withID(func(w http.ResponseWriter, r *http.Request, id uuid.UUID) {
		respond(w, r, 0, nil, s.DeleteOverride(r.Context(), id))
	})(w, r)
}

func (s *Service) httpPreview(w http.ResponseWriter, r *http.Request) {
	in, err := decode[PreviewInput](w, r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	v, err := s.Preview(r.Context(), in)
	respond(w, r, http.StatusOK, v, err)
}
