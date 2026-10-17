package controls

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ProviderRule is Sooquna's switch for one gateway or courier (31): off
// everywhere, or off in some countries (on top of the countries the
// integration supports).
type ProviderRule struct {
	Disabled          bool     `json:"disabled,omitempty"`
	DisabledCountries []string `json:"disabled_countries,omitempty"`
}

// ProviderAvailability is platform_settings["provider_availability"].
type ProviderAvailability struct {
	Payments map[string]ProviderRule `json:"payments"`
	Couriers map[string]ProviderRule `json:"couriers"`
}

func (s *Service) providerAvailability(ctx context.Context) ProviderAvailability {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.provAt.IsZero() && s.now().Sub(s.provAt) < cacheTTL {
		return s.prov
	}
	var raw []byte
	err := s.platform.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key = 'provider_availability'`).Scan(&raw)
	var v ProviderAvailability
	switch {
	case err == nil:
		_ = json.Unmarshal(raw, &v)
	case !errors.Is(err, pgx.ErrNoRows):
		return s.prov // keep the last known state
	}
	s.prov, s.provAt = v, s.now()
	return v
}

func allowed(rules map[string]ProviderRule, name, country string) bool {
	r, ok := rules[name]
	if !ok {
		return true
	}
	return !r.Disabled && !slices.ContainsFunc(r.DisabledCountries, func(c string) bool { return strings.EqualFold(c, country) })
}

// PaymentAllowed reports whether Sooquna lets stores in country use a gateway.
func (s *Service) PaymentAllowed(ctx context.Context, provider, country string) bool {
	return allowed(s.providerAvailability(ctx).Payments, provider, country)
}

// CourierAllowed is the same for couriers.
func (s *Service) CourierAllowed(ctx context.Context, carrier, country string) bool {
	return allowed(s.providerAvailability(ctx).Couriers, carrier, country)
}
