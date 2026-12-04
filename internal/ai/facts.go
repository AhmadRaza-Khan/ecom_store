package ai

import (
	"context"
	"encoding/json"

	"github.com/sooquna/sooquna/internal/ai/validate"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// StoreProfile is what get_store_profile tells the model (brief section 4):
// enough to write accurate copy, nothing about customers or orders.
type StoreProfile struct {
	Name          string   `json:"name"`
	Country       string   `json:"country"`
	Currency      string   `json:"currency"`
	PrimaryLocale string   `json:"primary_language"`
	Languages     []string `json:"languages"` // published storefront languages
	Payments      []string `json:"payment_methods"`
	Delivery      []string `json:"delivery_methods"`
	FreeShipping  bool     `json:"free_shipping_offered"`
	ProductTypes  []string `json:"product_types"`
	Products      int64    `json:"product_count"`
	Collections   int64    `json:"collection_count"`
}

var cardGateways = map[string]bool{"skipcash": true, "qnb": true, "sadad": true, "myfatoorah": true, "tap": true, "stripe": true, "checkout": true}

// profile reads the store's real settings (read-only, store-scoped).
func (s *Service) profile(ctx context.Context) (StoreProfile, error) {
	sc := current(ctx)
	p := StoreProfile{Name: sc.Name, Country: sc.Country, Currency: sc.Currency, PrimaryLocale: sc.PrimaryLocale,
		Languages: []string{}, Payments: []string{}, Delivery: []string{}, ProductTypes: []string{}}
	if p.PrimaryLocale == "" {
		p.PrimaryLocale = "en"
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT locale FROM store_locales WHERE published ORDER BY locale`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var l string
			if err := rows.Scan(&l); err != nil {
				rows.Close()
				return err
			}
			p.Languages = append(p.Languages, l)
		}
		rows.Close()
		if !contains(p.Languages, p.PrimaryLocale) {
			p.Languages = append([]string{p.PrimaryLocale}, p.Languages...)
		}

		rows, err = tx.Query(ctx, `SELECT provider, settings FROM payment_providers WHERE enabled`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var prov string
			var settings []byte
			if err := rows.Scan(&prov, &settings); err != nil {
				rows.Close()
				return err
			}
			switch {
			case prov == "cod":
				p.Payments = appendOnce(p.Payments, "cod")
			case prov == "bank_transfer" || prov == "manual":
				p.Payments = appendOnce(p.Payments, "bank_transfer")
			case cardGateways[prov]:
				p.Payments = appendOnce(p.Payments, "card")
				var st map[string]any
				_ = json.Unmarshal(settings, &st)
				if v, _ := st["apple_pay"].(bool); v {
					p.Payments = appendOnce(p.Payments, "apple_pay")
				}
				if v, _ := st["google_pay"].(bool); v {
					p.Payments = appendOnce(p.Payments, "google_pay")
				}
			}
		}
		rows.Close()

		var shipping, international, local, sameDay, pickup, free bool
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM shipping_rates),
			EXISTS (SELECT 1 FROM shipping_zones z, jsonb_array_elements(z.countries) c WHERE c->>'code' = '*' OR c->>'code' <> $1),
			EXISTS (SELECT 1 FROM local_delivery_settings WHERE enabled),
			EXISTS (SELECT 1 FROM local_delivery_settings WHERE enabled AND coalesce(schedule->>'same_day_cutoff', '') <> ''),
			EXISTS (SELECT 1 FROM locations WHERE pickup_enabled),
			EXISTS (SELECT 1 FROM shipping_rates WHERE price = 0 OR free_over IS NOT NULL)
			  OR EXISTS (SELECT 1 FROM local_delivery_areas WHERE price = 0 OR free_over IS NOT NULL)`, sc.Country).
			Scan(&shipping, &international, &local, &sameDay, &pickup, &free); err != nil {
			return err
		}
		for _, d := range []struct {
			on   bool
			name string
		}{{shipping, "shipping"}, {international, "international"}, {local, "local_delivery"}, {sameDay, "same_day"}, {pickup, "pickup"}} {
			if d.on {
				p.Delivery = append(p.Delivery, d.name)
			}
		}
		p.FreeShipping = free

		if err := tx.QueryRow(ctx, `SELECT count(*) FROM products WHERE deleted_at IS NULL`).Scan(&p.Products); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM collections`).Scan(&p.Collections); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT product_type FROM products WHERE deleted_at IS NULL AND product_type <> ''
			GROUP BY product_type ORDER BY count(*) DESC LIMIT 10`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err != nil {
				rows.Close()
				return err
			}
			p.ProductTypes = append(p.ProductTypes, t)
		}
		rows.Close()
		return rows.Err()
	})
	return p, err
}

func appendOnce(list []string, v string) []string {
	if contains(list, v) {
		return list
	}
	return append(list, v)
}

// facts turns the profile into what the claim checks allow.
func (p StoreProfile) facts(source string) validate.Facts {
	return validate.Facts{Payments: p.Payments, Delivery: p.Delivery, FreeShipping: p.FreeShipping, Source: source}
}
