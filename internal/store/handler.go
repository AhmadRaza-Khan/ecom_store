package store

import (
	"net/http"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/oauth"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/store/storedb"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

// UserRoutes: creating stores is not store-scoped.
func (s *Service) UserRoutes(rt *authz.Router) {
	rt.Get("/stores/handles/check", authz.Decl{Authenticated: true}, s.httpCheckHandle)
	rt.Post("/stores", authz.Decl{Authenticated: true, NoAudit: true, Why: "audited by provisioning (store.created event)"}, s.httpCreate)
}

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/summary", authz.Decl{AnyMember: true}, s.httpSummary)
	rt.Get("/provisioning", authz.Decl{AnyMember: true}, s.httpProvisioning)
	rt.Get("/setup-guide", authz.Decl{AnyMember: true}, s.httpGuide)
	rt.Post("/setup-guide/dismiss", authz.Decl{Permission: authz.SettingsGeneral}, s.httpDismiss)
	rt.Get("/launch", authz.Decl{Permission: authz.SettingsGeneral}, s.httpReadiness)
	rt.Post("/launch", authz.Decl{Permission: authz.SettingsGeneral}, s.httpLaunch)
	rt.Get("/settings/general", authz.Decl{Permission: authz.SettingsGeneral}, s.httpGeneral)
	rt.Patch("/settings/general", authz.Decl{Permission: authz.SettingsGeneral}, s.httpUpdateGeneral)
}

func (s *Service) httpCheckHandle(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.CheckHandle(r.Context(), q.Get("handle"), q.Get("name"))
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	var in CreateInput
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p, _ := oauth.PrincipalFrom(r.Context())
	u, err := s.ids.UserByID(r.Context(), p.UserID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := s.Create(r.Context(), u, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, res)
}

func (s *Service) httpSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc, _ := tenancy.FromContext(ctx)
	e, _ := authz.FromContext(ctx)
	st, err := storedb.New(s.platform).GetStore(ctx, sc.ID)
	if err != nil {
		httpx.WriteError(w, r, ErrNotFound)
		return
	}
	sub, err := s.billing.Subscription(ctx, sc.ID)
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	set, _ := storedb.New(s.platform).GetStoreSettings(ctx, sc.ID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"id": st.ID, "handle": st.Handle, "name": st.Name, "status": st.Status, "is_development": st.IsDevelopment,
		"country": st.Country, "currency": st.Currency, "timezone": st.Timezone, "primary_locale": st.PrimaryLocale,
		"enabled_locales": st.EnabledLocales, "storefront_url": "https://" + s.StorefrontHost(st.Handle),
		"launched": st.LaunchedAt != nil, "password_protected": set.PasswordProtected, "brand": set.Brand,
		"subscription": sub,
		"me":           map[string]any{"kind": e.Kind, "owner": e.Owner(), "permissions": e.Permissions, "location_ids": e.LocationIDs},
	})
}

func (s *Service) httpProvisioning(w http.ResponseWriter, r *http.Request) {
	p, err := s.Provisioning(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

func (s *Service) httpGuide(w http.ResponseWriter, r *http.Request) {
	g, err := s.SetupGuide(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, g)
}

func (s *Service) httpDismiss(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dismissed bool `json:"dismissed"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.DismissGuide(r.Context(), in.Dismissed); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpReadiness(w http.ResponseWriter, r *http.Request) {
	res, err := s.LaunchReadiness(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) httpLaunch(w http.ResponseWriter, r *http.Request) {
	if err := s.Launch(r.Context()); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpGeneral(w http.ResponseWriter, r *http.Request) {
	g, err := s.General(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, g)
}

func (s *Service) httpUpdateGeneral(w http.ResponseWriter, r *http.Request) {
	var in General
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	g, err := s.UpdateGeneral(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, g)
}
