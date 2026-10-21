package shipping

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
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

// DestinationOf reads what matching needs from an address.
func DestinationOf(a address.Address) Destination {
	return Destination{Country: strings.ToUpper(a.CountryCode), Province: a.ProvinceCode, City: a.City, Zip: a.Zip, Lat: a.Latitude, Lng: a.Longitude}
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
	if s.quoter != nil {
		if err := s.quoteCarrierRates(ctx, tx, &cfg, lines, req.Destination); err != nil {
			return Result{}, err
		}
	}
	return cfg.Calculate(Request{Lines: lines, Destination: DestinationOf(req.Destination)}), nil
}

// ---------- courier-calculated rates ----------

// CarrierQuote is one parcel to price with a courier.
type CarrierQuote struct {
	Carrier     string
	Service     string
	LocationID  uuid.UUID // ships from here
	Destination address.Address
	Grams       int64
	Value       int64 // goods, minor units
	Currency    string
}

// CarrierQuoter prices parcels with the store's couriers (module couriers):
// Quoter reads what it needs inside tx and returns a function that only
// calls the couriers, so quotes run in parallel outside the transaction.
type CarrierQuoter interface {
	Quoter(ctx context.Context, tx db.TenantTx) (func(context.Context, CarrierQuote) (int64, bool), error)
}

func (s *Service) SetQuoter(q CarrierQuoter) { s.quoter = q }

// quoteTimeout bounds courier quotes at checkout (14 §6): a courier that
// doesn't answer in time gets its fallback price.
const quoteTimeout = 2500 * time.Millisecond

// quoteCarrierRates sets courier-calculated rates' prices for this cart:
// the quote plus the merchant's markup, the fallback, or -1 (hidden).
func (s *Service) quoteCarrierRates(ctx context.Context, tx db.TenantTx, cfg *Config, lines []Line, dest address.Address) error {
	type job struct {
		rate *Rate
		q    CarrierQuote
	}
	var jobs []job
	country := strings.ToUpper(dest.CountryCode)
	cur := current(ctx).Currency
	for pi := range cfg.Profiles {
		p := &cfg.Profiles[pi]
		var grams, value int64
		for _, l := range lines {
			if pr := cfg.profileOf(l.VariantID); l.RequiresShipping && pr != nil && pr.ID == p.ID {
				grams += l.WeightGrams * l.Quantity
				value += l.Subtotal
			}
		}
		for gi := range p.Groups {
			g := &p.Groups[gi]
			from := uuid.Nil
			for _, id := range g.LocationIDs {
				if slices.ContainsFunc(cfg.Locations, func(l Location) bool { return l.ID == id }) {
					from = id
					break
				}
			}
			for zi := range g.Zones {
				z := &g.Zones[zi]
				covers := slices.ContainsFunc(z.Countries, func(c CountrySel) bool { return c.Code == "*" || strings.EqualFold(c.Code, country) })
				for ri := range z.Rates {
					r := &z.Rates[ri]
					if r.Type != RateCarrier || r.Carrier == nil {
						continue
					}
					r.Price = -1
					if !covers || value == 0 || from == uuid.Nil {
						continue
					}
					jobs = append(jobs, job{rate: r, q: CarrierQuote{Carrier: r.Carrier.Carrier, Service: r.Carrier.Service, LocationID: from,
						Destination: dest, Grams: grams, Value: value, Currency: cur}})
				}
			}
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	quote, err := s.quoter.Quoter(ctx, tx)
	if err != nil {
		return err
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quoteTimeout)
	defer cancel()
	type answer struct {
		i     int
		price int64
		ok    bool
	}
	answers := make(chan answer, len(jobs))
	for i, j := range jobs {
		go func() {
			p, ok := quote(qctx, j.q)
			answers <- answer{i, p, ok}
		}()
	}
	got := make([]answer, len(jobs))
	for range jobs {
		select {
		case a := <-answers:
			got[a.i] = a
		case <-qctx.Done():
		}
	}
	for i, j := range jobs {
		c := j.rate.Carrier
		if a := got[i]; a.ok {
			j.rate.Price = max(0, a.price+(a.price*c.MarkupBps+5000)/10000+c.MarkupFixed)
		} else if c.Fallback != nil {
			j.rate.Price = *c.Fallback
		}
	}
	return nil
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
// list, as in Sooquna); restOfWorld means every country.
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
