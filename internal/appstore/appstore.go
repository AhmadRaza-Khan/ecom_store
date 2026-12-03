// Package appstore is the admin's Apps section (specs-v2/43, pass 1): the
// App Store of Sooquna's own apps and the store's installed apps.
//
// Sooquna's apps are free and come in three kinds, each kept by the service
// that runs it:
//   - feature: the optional store features (internal/features); the built-in
//     ones stay under Online store › Features and are never apps
//   - payment: card and pay-later providers (internal/payments); COD, bank
//     transfer and manual payments are built in
//   - courier: shipping-label and tracking couriers (internal/couriers)
//
// Installed state lives in store_apps (internal/storeapps). Installing a
// feature switches it on; installing a provider or courier lists it in its
// settings page to set up. Uninstalling switches it off and hides it, and
// keeps the store's data and options, so installing again restores them
// (and refunds, tracking and cancellations of what an app already did
// still work). Third-party apps join this store in later passes of 43.
package appstore

import (
	"context"
	"slices"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/couriers"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/storeapps"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Kinds and the App Store categories beyond the features' own.
const (
	KindFeature = "feature"
	KindPayment = "payment"
	KindCourier = "courier"

	CategoryPayments = "payments"
	CategoryShipping = "shipping"

	Developer = "Sooquna"
)

var (
	ErrNotFound         = errs.NotFound("app_not_found", "This app doesn't exist.")
	ErrAlreadyInstalled = errs.Conflict("app_installed", "This app is already installed.")
	ErrNotInstalled     = errs.Conflict("app_not_installed", "This app isn't installed.")
)

// App is one of Sooquna's apps as the store has it. Names and descriptions
// of feature apps are translated in the admin (feat.<key>.*); providers and
// couriers carry their own name.
type App struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Category  string `json:"category"`
	Name      string `json:"name,omitempty"`
	Developer string `json:"developer"`
	Price     int64  `json:"price"` // Sooquna's apps are free
	// Installed: listed under Apps. Active: doing its job (a feature
	// switched on, a provider or courier set up and switched on).
	Installed bool `json:"installed"`
	Active    bool `json:"active"`
	// Preinstalled: new stores get it (features on by default).
	Preinstalled bool `json:"preinstalled"`
	// Available: can be installed here. Unavailable says why not:
	// plan | locked | platform | currency.
	Available   bool   `json:"available"`
	Unavailable string `json:"unavailable,omitempty"`
	// Manage: the admin page (under /store/{handle}) that sets it up or
	// manages its data.
	Manage string `json:"manage,omitempty"`
	// The kind's own state, for the admin's controls.
	Feature *features.State        `json:"feature,omitempty"`
	Gateway *payments.GatewayInfo  `json:"gateway,omitempty"`
	Payment *payments.ProviderView `json:"payment,omitempty"`
	Carrier *couriers.Info         `json:"carrier,omitempty"`
	Courier *couriers.AccountView  `json:"courier,omitempty"`
}

type Service struct {
	tdb      *db.TenantDB
	features *features.Service
	payments *payments.Service
	couriers *couriers.Service
}

func NewService(tdb *db.TenantDB, f *features.Service, p *payments.Service, c *couriers.Service) *Service {
	return &Service{tdb: tdb, features: f, payments: p, couriers: c}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

// List is every Sooquna app with this store's state. Every member sees
// which apps are installed (the sidebar needs it); the providers' and
// couriers' setup shows to those who may change it.
func (s *Service) List(ctx context.Context) ([]App, error) {
	var explicit map[string]bool
	if err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		explicit, err = storeapps.Explicit(ctx, tx)
		return err
	}); err != nil {
		return nil, err
	}
	out := []App{}
	if s.features != nil {
		states, err := s.features.List(ctx)
		if err != nil {
			return nil, err
		}
		for i := range states {
			st := states[i]
			if st.BuiltIn {
				continue
			}
			a := App{Key: st.Key, Kind: KindFeature, Category: string(st.Category), Developer: Developer, Installed: st.Installed,
				Active: st.Enabled, Preinstalled: st.DefaultEnabled, Available: st.Available && !st.Locked, Manage: st.Admin, Feature: &st}
			switch {
			case st.Locked:
				a.Unavailable = "locked"
			case !st.Available:
				a.Unavailable = "plan"
			}
			out = append(out, a)
		}
	}
	if s.payments != nil {
		views := map[string]payments.ProviderView{}
		if authz.Require(ctx, authz.SettingsPayments) == nil {
			vs, err := s.payments.Providers(ctx)
			if err != nil {
				return nil, err
			}
			for _, v := range vs {
				views[v.Provider] = v
			}
		}
		for _, info := range s.payments.Gateways() {

			a := App{Key: info.Provider, Kind: KindPayment, Category: CategoryPayments, Name: info.Name, Developer: Developer,
				Installed: explicit[info.Provider], Available: true, Manage: "/settings/payment-methods", Gateway: &info}
			if v, ok := views[info.Provider]; ok {
				a.Payment = &v
				a.Active = v.Enabled
				a.Available, a.Unavailable = v.Available, v.Unavailable
			}
			out = append(out, a)
		}
	}
	if s.couriers != nil {
		views := map[string]couriers.AccountView{}
		if authz.Require(ctx, authz.SettingsShipping) == nil {
			vs, err := s.couriers.Accounts(ctx)
			if err != nil {
				return nil, err
			}
			for _, v := range vs {
				views[v.Carrier] = v
			}
		}
		for _, info := range s.couriers.Carriers() {

			a := App{Key: info.Carrier, Kind: KindCourier, Category: CategoryShipping, Name: info.Name, Developer: Developer,
				Installed: explicit[info.Carrier], Available: s.couriers.Available(ctx, info.Carrier), Manage: "/settings/shipping", Carrier: &info}
			if !a.Available {
				a.Unavailable = "platform"
			}
			if v, ok := views[info.Carrier]; ok {
				a.Courier = &v
				a.Active = v.Enabled
			}
			out = append(out, a)
		}
	}
	return out, nil
}

// Get is one app.
func (s *Service) Get(ctx context.Context, key string) (App, error) {
	all, err := s.List(ctx)
	if err != nil {
		return App{}, err
	}
	i := slices.IndexFunc(all, func(a App) bool { return a.Key == key })
	if i < 0 {
		return App{}, ErrNotFound
	}
	return all[i], nil
}

// set installs or uninstalls an app of a kind. Installing a feature
// switches it on; a provider or courier is listed in its settings page to
// set up. Uninstalling switches it off and removes it from Apps; its data
// stays.
func (s *Service) set(ctx context.Context, kind, key string, installed bool) (App, error) {
	a, err := s.Get(ctx, key)
	if err != nil {
		return App{}, err
	}
	if a.Kind != kind {
		return App{}, ErrNotFound
	}
	switch {
	case installed && a.Installed:
		return a, ErrAlreadyInstalled
	case !installed && !a.Installed:
		return a, ErrNotInstalled
	case installed && !a.Available:
		return a, errs.Invalid("app_unavailable", "This app isn't available for your store.")
	}
	switch a.Kind {
	case KindFeature:
		if installed {
			_, err = s.features.Install(ctx, key)
		} else {
			_, err = s.features.Uninstall(ctx, key)
		}
	case KindPayment:
		_, err = s.payments.SetInstalled(ctx, key, installed)
	case KindCourier:
		_, err = s.couriers.SetInstalled(ctx, key, installed)
	}
	if err != nil {
		return a, err
	}
	return s.Get(ctx, key)
}
