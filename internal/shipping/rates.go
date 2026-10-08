package shipping

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/address"
	"github.com/ecom-platform/ecom/internal/platform/db"
)

// RateLine is one cart line for rate calculation.
type RateLine struct {
	VariantID uuid.UUID `json:"variant_id"`
	Quantity  int64     `json:"quantity"`
	// Line total after discounts; nil = price x quantity.
	Subtotal *int64 `json:"-"`
	// Locations with stock for this line (module 11); nil = any.
	LocationIDs []uuid.UUID `json:"-"`
}

type RateRequest struct {
	Lines       []RateLine
	Destination address.Address
}

// DestinationOf reads what matching needs from an address: Qatar zones use
// the municipality as the region and the blue-plate zone number as the code.
func DestinationOf(a address.Address) Destination {
	d := Destination{Country: strings.ToUpper(a.CountryCode), Province: a.ProvinceCode, Zip: a.Zip, Lat: a.Latitude, Lng: a.Longitude}
	if d.Country == "QA" {
		d.Province = a.City
		d.Zone = a.Extra["zone"]
	}
	return d
}

// config loads what the engine needs for these variants inside tx.
func (s *Service) config(ctx context.Context, tx db.TenantTx, variants []uuid.UUID) (Config, error) {
	t, err := s.loadTree(ctx, tx, nil)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{Profiles: t.engine, VariantProfile: map[uuid.UUID]uuid.UUID{}}
	rows, err := tx.Query(ctx, `SELECT variant_id, profile_id FROM shipping_profile_variants WHERE variant_id = ANY($1::uuid[])`, variants)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var v, p uuid.UUID
		if err := rows.Scan(&v, &p); err != nil {
			rows.Close()
			return cfg, err
		}
		cfg.VariantProfile[v] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cfg, err
	}
	locs, err := s.inventory.LocationsIn(ctx, tx)
	if err != nil {
		return cfg, err
	}
	del, err := loadDelivery(ctx, tx)
	if err != nil {
		return cfg, err
	}
	areas, err := loadAreas(ctx, tx, nil)
	if err != nil {
		return cfg, err
	}
	byLoc := map[uuid.UUID][]LocalArea{}
	for _, a := range areas {
		byLoc[a.location] = append(byLoc[a.location], a.LocalArea)
	}
	for _, l := range locs {
		if !l.Active {
			continue
		}
		d := del[l.ID]
		cfg.Locations = append(cfg.Locations, Location{ID: l.ID, Name: l.Name, Country: l.Address.CountryCode, Lat: l.Address.Latitude,
			Lng: l.Address.Longitude, Delivery: d.enabled, Instructions: d.instructions, Areas: byLoc[l.ID], Pickup: l.PickupEnabled,
			PickupReadyTime: l.PickupReadyTime, PickupInstructions: l.PickupInstructions,
			AddressLines: l.Address.Lines("en", func(c string) string { return c })})
	}
	return cfg, nil
}

// Calculate returns the shipping, local delivery and pickup options for a
// cart inside tx (checkout, module 11).
func (s *Service) Calculate(ctx context.Context, tx db.TenantTx, req RateRequest) (Result, error) {
	idList := make([]uuid.UUID, len(req.Lines))
	for i, l := range req.Lines {
		idList[i] = l.VariantID
	}
	info, err := s.catalog.VariantShippingInfo(ctx, tx, idList)
	if err != nil {
		return Result{}, err
	}
	cfg, err := s.config(ctx, tx, idList)
	if err != nil {
		return Result{}, err
	}
	var lines []Line
	for _, l := range req.Lines {
		v, ok := info[l.VariantID]
		if !ok {
			continue
		}
		sub := v.Price * l.Quantity
		if l.Subtotal != nil {
			sub = *l.Subtotal
		}
		lines = append(lines, Line{VariantID: l.VariantID, Quantity: l.Quantity, Subtotal: sub, WeightGrams: v.WeightGrams,
			RequiresShipping: v.RequiresShipping, LocationIDs: l.LocationIDs})
	}
	return cfg.Calculate(Request{Lines: lines, Destination: DestinationOf(req.Destination)}), nil
}

// ---------- admin preview ("Test your rates") ----------

type PreviewInput struct {
	Lines []struct {
		VariantID uuid.UUID `json:"variant_id"`
		Quantity  int64     `json:"quantity"`
	} `json:"lines"`
	Destination address.Address `json:"destination"`
}

type PreviewOption struct {
	Option
	PriceDecimal string            `json:"price_decimal"`
	Slots        []DayAvailability `json:"slots,omitempty"`
}

type PreviewLine struct {
	VariantID uuid.UUID `json:"variant_id"`
	Title     string    `json:"title"`
	Quantity  int64     `json:"quantity"`
	Profile   string    `json:"profile"`
}

type Preview struct {
	RequiresShipping bool            `json:"requires_shipping"`
	Options          []PreviewOption `json:"options"`
	Lines            []PreviewLine   `json:"lines"`
	Unshippable      []uuid.UUID     `json:"unshippable"`
	DeliveryMinimum  *string         `json:"delivery_minimum,omitempty"`
}

func (s *Service) Preview(ctx context.Context, in PreviewInput) (Preview, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return Preview{}, err
	}
	if len(in.Lines) == 0 || len(in.Lines) > 100 {
		return Preview{}, fieldErr("lines", "required", "Add 1 to 100 products.")
	}
	if strings.TrimSpace(in.Destination.CountryCode) == "" {
		return Preview{}, fieldErr("destination.country_code", "required", "Choose a country.")
	}
	cur := current(ctx).Currency
	var out Preview
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		req := RateRequest{Destination: in.Destination}
		var idList []uuid.UUID
		for _, l := range in.Lines {
			if l.Quantity < 1 || l.Quantity > 10000 {
				return fieldErr("lines", "invalid", "Quantities go from 1 to 10,000.")
			}
			req.Lines = append(req.Lines, RateLine{VariantID: l.VariantID, Quantity: l.Quantity})
			idList = append(idList, l.VariantID)
		}
		res, err := s.Calculate(ctx, tx, req)
		if err != nil {
			return err
		}
		info, err := s.catalog.VariantShippingInfo(ctx, tx, idList)
		if err != nil {
			return err
		}
		cfg, err := s.config(ctx, tx, idList)
		if err != nil {
			return err
		}
		for _, l := range in.Lines {
			v, ok := info[l.VariantID]
			if !ok {
				return fieldErr("lines", "not_found", "A product in the cart no longer exists.")
			}
			p := cfg.profileOf(l.VariantID)
			name := ""
			if p != nil {
				name = p.Name
			}
			out.Lines = append(out.Lines, PreviewLine{VariantID: l.VariantID, Title: v.Title, Quantity: l.Quantity, Profile: name})
		}
		out.RequiresShipping, out.Unshippable, out.Options = res.RequiresShipping, res.Unshippable, []PreviewOption{}
		out.DeliveryMinimum = optDecimal(res.DeliveryMinimum, cur)
		for _, o := range res.Options {
			po := PreviewOption{Option: o, PriceDecimal: decimal(o.Price, cur)}
			if o.Kind == KindLocalDelivery && o.LocationID != nil {
				if po.Slots, err = s.SlotsIn(ctx, tx, *o.LocationID, time.Now()); err != nil {
					return err
				}
			}
			out.Options = append(out.Options, po)
		}
		return nil
	})
	return out, err
}

// ShipsTo lists the countries any shipping zone covers (checkout's country
// list, as in Shopify); restOfWorld means every country.
func (s *Service) ShipsTo(ctx context.Context, tx db.TenantTx) (countries []string, restOfWorld bool, err error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT c->>'code' FROM shipping_zones z, jsonb_array_elements(z.countries) c
		WHERE EXISTS (SELECT 1 FROM shipping_rates r WHERE r.zone_id = z.id)`)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, false, err
		}
		if code == "*" {
			restOfWorld = true
			continue
		}
		countries = append(countries, code)
	}
	return countries, restOfWorld, rows.Err()
}
