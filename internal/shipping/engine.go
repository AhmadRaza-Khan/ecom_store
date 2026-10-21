// Package shipping holds shipping profiles, zones and rates, local delivery
// and pickup (specs 14), modelled on Sooquna. engine.go is the pure rate
// calculation checkout (module 11) runs; the service loads its inputs.
package shipping

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// ---------- configuration (what the merchant set up) ----------

type RateType string

const (
	RateFlat        RateType = "flat"
	RatePriceBased  RateType = "price_based"
	RateWeightBased RateType = "weight_based"
	RateCarrier     RateType = "carrier" // the courier's live quote (Price is set before calculating; -1: unavailable)
)

// CarrierRate is a courier-calculated rate's settings.
type CarrierRate struct {
	Carrier     string
	Service     string // "" = the courier's default for the route
	MarkupBps   int64  // hundredths of a percent added to the quote
	MarkupFixed int64  // minor units added after the percentage
	Fallback    *int64 // shown when the courier doesn't answer; nil hides the rate
}

type Rate struct {
	ID          uuid.UUID
	Name        string
	Type        RateType
	Price       int64  // minor units
	Min, Max    *int64 // price_based: minor units; weight_based: grams
	FreeOver    *int64 // free when the profile's subtotal reaches this
	Transit     string
	Description string
	Carrier     *CarrierRate
}

// CountrySel is one country of a zone; no provinces means the whole country.
// Code "*" is "Rest of world".
type CountrySel struct {
	Code      string   `json:"code"`
	Provinces []string `json:"provinces"`
}

type Zone struct {
	ID        uuid.UUID
	Name      string
	Countries []CountrySel
	Rates     []Rate
}

type Group struct {
	ID          uuid.UUID
	LocationIDs []uuid.UUID
	Zones       []Zone
}

type Profile struct {
	ID      uuid.UUID
	Name    string
	Default bool
	Groups  []Group
}

type LocalArea struct {
	ID       uuid.UUID
	Name     string
	Kind     string       // radius | polygon | codes
	RadiusM  int          // radius
	Polygon  [][2]float64 // [lng, lat] points
	Codes    []string     // postal codes; "123*" is a prefix
	Price    int64
	MinOrder int64
	FreeOver *int64
}

type Location struct {
	ID       uuid.UUID
	Name     string
	Country  string
	Lat, Lng *float64
	// Local delivery.
	Delivery     bool
	Instructions string
	Areas        []LocalArea
	// Pickup.
	Pickup             bool
	PickupReadyTime    string
	PickupInstructions string
	AddressLines       []string
}

type Config struct {
	Profiles  []Profile
	Locations []Location
	// VariantProfile maps variants in custom profiles; others use the default.
	VariantProfile map[uuid.UUID]uuid.UUID
}

// ---------- request ----------

type Line struct {
	VariantID        uuid.UUID
	Quantity         int64
	Subtotal         int64 // line total after discounts, minor units
	WeightGrams      int64 // per unit
	RequiresShipping bool
	// Locations that can fulfil this line (stock), nil = any.
	LocationIDs []uuid.UUID
}

type Destination struct {
	Country  string
	Province string // state / province code
	City     string
	Zip      string
	Lat, Lng *float64
}

type Request struct {
	Lines       []Line
	Destination Destination
}

// ---------- result ----------

type Kind string

const (
	KindShipping      Kind = "shipping"
	KindLocalDelivery Kind = "local_delivery"
	KindPickup        Kind = "pickup"
)

// Option is one choice shown at checkout.
type Option struct {
	Handle      string     `json:"handle"` // stable id, verified when the order is placed
	Kind        Kind       `json:"kind"`
	Title       string     `json:"title"`
	Price       int64      `json:"price"`
	Transit     string     `json:"transit,omitempty"`
	Description string     `json:"description,omitempty"`
	LocationID  *uuid.UUID `json:"location_id,omitempty"`
	// Local delivery: the area that matched. Pickup: distance when known.
	AreaID     *uuid.UUID `json:"area_id,omitempty"`
	DistanceKm *float64   `json:"distance_km,omitempty"`
	Address    []string   `json:"address,omitempty"`
	ReadyTime  string     `json:"ready_time,omitempty"`
	// RateIDs are the profile rates combined into this option.
	RateIDs []uuid.UUID `json:"rate_ids,omitempty"`
}

type Result struct {
	RequiresShipping bool     `json:"requires_shipping"`
	Options          []Option `json:"options"`
	// Shipping (not delivery/pickup) is unavailable for these variants: no
	// zone or no rate of their profile covers the destination.
	Unshippable []uuid.UUID `json:"unshippable"`
	// Local delivery reached the address but the order is below its minimum.
	DeliveryMinimum *int64 `json:"delivery_minimum,omitempty"`
}

// ---------- calculation ----------

// Calculate returns shipping rates (profiles combined), local delivery and
// pickup options for the request.
func (c Config) Calculate(req Request) Result {
	res := Result{Options: []Option{}, Unshippable: []uuid.UUID{}}
	var physical []Line
	var subtotal int64
	for _, l := range req.Lines {
		if l.RequiresShipping && l.Quantity > 0 {
			physical = append(physical, l)
			subtotal += l.Subtotal
		}
	}
	if len(physical) == 0 {
		return res
	}
	res.RequiresShipping = true
	dest := req.Destination
	dest.Country = strings.ToUpper(dest.Country)

	res.Options = append(res.Options, c.shippingOptions(physical, dest, &res)...)
	if o, min := c.localDelivery(physical, subtotal, dest); o != nil {
		res.Options = append(res.Options, *o)
	} else if min != nil {
		res.DeliveryMinimum = min
	}
	res.Options = append(res.Options, c.pickup(dest)...)
	return res
}

type profileRates struct {
	profile uuid.UUID
	rates   []Rate
}

func (c Config) defaultProfile() *Profile {
	for i := range c.Profiles {
		if c.Profiles[i].Default {
			return &c.Profiles[i]
		}
	}
	return nil
}

func (c Config) profileOf(variant uuid.UUID) *Profile {
	if id, ok := c.VariantProfile[variant]; ok {
		for i := range c.Profiles {
			if c.Profiles[i].ID == id {
				return &c.Profiles[i]
			}
		}
	}
	return c.defaultProfile()
}

func (c Config) shippingOptions(lines []Line, dest Destination, res *Result) []Option {
	// Lines by profile, in profile order.
	byProfile := map[uuid.UUID][]Line{}
	var order []*Profile
	for _, l := range lines {
		p := c.profileOf(l.VariantID)
		if p == nil {
			res.Unshippable = append(res.Unshippable, l.VariantID)
			continue
		}
		if _, ok := byProfile[p.ID]; !ok {
			order = append(order, p)
		}
		byProfile[p.ID] = append(byProfile[p.ID], l)
	}
	var all []profileRates
	for _, p := range order {
		ls := byProfile[p.ID]
		var sub, grams int64
		for _, l := range ls {
			sub += l.Subtotal
			grams += l.WeightGrams * l.Quantity
		}
		zone := matchZone(*p, ls, dest)
		var rates []Rate
		if zone != nil {
			for _, r := range zone.Rates {
				if r.applies(sub, grams) {
					if r.FreeOver != nil && sub >= *r.FreeOver {
						r.Price = 0
					}
					rates = append(rates, r)
				}
			}
		}
		if len(rates) == 0 {
			for _, l := range ls {
				res.Unshippable = append(res.Unshippable, l.VariantID)
			}
			continue
		}
		all = append(all, profileRates{profile: p.ID, rates: rates})
	}
	if len(res.Unshippable) > 0 || len(all) == 0 {
		return nil // the cart can't be shipped as a whole
	}
	out := combine(all)
	slices.SortStableFunc(out, func(a, b Option) int { return cmpInt(a.Price, b.Price) })
	return out
}

// combine merges the profiles' rates the way Sooquna does: rates with the
// same name in every profile are added up; when no name is shared, the
// cheapest rate of each profile is added into one "Shipping" rate.
func combine(all []profileRates) []Option {
	if len(all) == 1 {
		out := make([]Option, 0, len(all[0].rates))
		for _, r := range all[0].rates {
			out = append(out, Option{Kind: KindShipping, Title: r.Name, Price: r.Price, Transit: r.Transit, Description: r.Description,
				RateIDs: []uuid.UUID{r.ID}, Handle: handle(KindShipping, r.Price, r.ID)})
		}
		return out
	}
	var out []Option
	for _, first := range all[0].rates {
		name := strings.ToLower(strings.TrimSpace(first.Name))
		total, ids, ok := int64(0), []uuid.UUID{}, true
		for _, pr := range all {
			best := -1
			for i, r := range pr.rates {
				if strings.ToLower(strings.TrimSpace(r.Name)) == name && (best < 0 || r.Price < pr.rates[best].Price) {
					best = i
				}
			}
			if best < 0 {
				ok = false
				break
			}
			total += pr.rates[best].Price
			ids = append(ids, pr.rates[best].ID)
		}
		if ok && !slices.ContainsFunc(out, func(o Option) bool { return strings.EqualFold(o.Title, first.Name) }) {
			out = append(out, Option{Kind: KindShipping, Title: first.Name, Price: total, Transit: first.Transit, Description: first.Description,
				RateIDs: ids, Handle: handle(KindShipping, total, ids...)})
		}
	}
	if len(out) > 0 {
		return out
	}
	var total int64
	var ids []uuid.UUID
	for _, pr := range all {
		best := pr.rates[0]
		for _, r := range pr.rates[1:] {
			if r.Price < best.Price {
				best = r
			}
		}
		total += best.Price
		ids = append(ids, best.ID)
	}
	return []Option{{Kind: KindShipping, Title: "Shipping", Price: total, RateIDs: ids, Handle: handle(KindShipping, total, ids...)}}
}

func (r Rate) applies(subtotal, grams int64) bool {
	var v int64
	switch r.Type {
	case RatePriceBased:
		v = subtotal
	case RateWeightBased:
		v = grams
	case RateCarrier:
		return r.Price >= 0
	default:
		return true
	}
	return (r.Min == nil || v >= *r.Min) && (r.Max == nil || v <= *r.Max)
}

// matchZone picks the profile's location group for these lines, then the
// most specific zone for the destination: a listed province beats a whole
// country, which beats "Rest of world".
func matchZone(p Profile, lines []Line, dest Destination) *Zone {
	for _, g := range p.Groups {
		if !groupCanFulfil(g, lines) {
			continue
		}
		var best *Zone
		bestScore := 0
		for i := range g.Zones {
			if s := zoneScore(g.Zones[i], dest); s > bestScore {
				best, bestScore = &g.Zones[i], s
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

func groupCanFulfil(g Group, lines []Line) bool {
	for _, l := range lines {
		if l.LocationIDs == nil {
			continue
		}
		if !slices.ContainsFunc(l.LocationIDs, func(id uuid.UUID) bool { return slices.Contains(g.LocationIDs, id) }) {
			return false
		}
	}
	return true
}

func zoneScore(z Zone, d Destination) int {
	score := 0
	for _, c := range z.Countries {
		switch {
		case c.Code == "*":
			score = max(score, 1)
		case strings.EqualFold(c.Code, d.Country) && len(c.Provinces) == 0:
			score = max(score, 2)
		// A zone's regions are state codes, or city names where a country has no states.
		case strings.EqualFold(c.Code, d.Country) && slices.ContainsFunc(c.Provinces, func(p string) bool {
			return (d.Province != "" && strings.EqualFold(p, d.Province)) || (d.City != "" && strings.EqualFold(p, d.City))
		}):
			score = max(score, 3)
		}
	}
	return score
}

// ---------- local delivery ----------

// localDelivery offers delivery from the closest location that delivers to
// the address (Sooquna). min is set when an area matched but the order is
// below its minimum.
func (c Config) localDelivery(lines []Line, subtotal int64, d Destination) (*Option, *int64) {
	type cand struct {
		loc  Location
		area LocalArea
		dist float64
	}
	var found []cand
	var minimum *int64
	for _, loc := range c.Locations {
		if !loc.Delivery || !strings.EqualFold(loc.Country, d.Country) || !canFulfilAt(lines, loc.ID) {
			continue
		}
		dist := math.Inf(1)
		if loc.Lat != nil && loc.Lng != nil && d.Lat != nil && d.Lng != nil {
			dist = haversineKm(*loc.Lat, *loc.Lng, *d.Lat, *d.Lng)
		}
		for _, a := range loc.Areas {
			if !a.covers(d, dist) {
				continue
			}
			if subtotal < a.MinOrder {
				if minimum == nil || a.MinOrder < *minimum {
					m := a.MinOrder
					minimum = &m
				}
				continue
			}
			found = append(found, cand{loc, a, dist})
			break // areas are checked in the merchant's order
		}
	}
	if len(found) == 0 {
		return nil, minimum
	}
	best := found[0]
	for _, f := range found[1:] {
		if f.dist < best.dist {
			best = f
		}
	}
	price := best.area.Price
	if best.area.FreeOver != nil && subtotal >= *best.area.FreeOver {
		price = 0
	}
	locID, areaID := best.loc.ID, best.area.ID
	o := &Option{Kind: KindLocalDelivery, Title: "Local delivery", Price: price, Description: best.loc.Instructions,
		LocationID: &locID, AreaID: &areaID, Handle: handle(KindLocalDelivery, price, locID, areaID)}
	if !math.IsInf(best.dist, 1) {
		km := math.Round(best.dist*10) / 10
		o.DistanceKm = &km
	}
	return o, nil
}

func canFulfilAt(lines []Line, loc uuid.UUID) bool {
	for _, l := range lines {
		if l.LocationIDs != nil && !slices.Contains(l.LocationIDs, loc) {
			return false
		}
	}
	return true
}

func (a LocalArea) covers(d Destination, distKm float64) bool {
	switch a.Kind {
	case "radius":
		return !math.IsInf(distKm, 1) && distKm*1000 <= float64(a.RadiusM)
	case "polygon":
		return d.Lat != nil && d.Lng != nil && pointInPolygon(*d.Lng, *d.Lat, a.Polygon)
	case "codes":
		zip := norm(d.Zip)
		if zip == "" {
			return false
		}
		for _, code := range a.Codes {
			code = norm(code)
			if code == "" {
				continue
			}
			if p, ok := strings.CutSuffix(code, "*"); ok {
				if strings.HasPrefix(zip, p) {
					return true
				}
				continue
			}
			if code == zip {
				return true
			}
		}
	}
	return false
}

func norm(s string) string { return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), " ", "")) }

// haversineKm is the great-circle distance between two points.
func haversineKm(lat1, lng1, lat2, lng2 float64) float64 {
	const r = 6371.0088
	rad := math.Pi / 180
	dLat, dLng := (lat2-lat1)*rad, (lng2-lng1)*rad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(h)))
}

// pointInPolygon is even-odd ray casting over [lng, lat] points (fine at
// city scale, where the earth's curvature doesn't matter).
func pointInPolygon(x, y float64, poly [][2]float64) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		xi, yi, xj, yj := poly[i][0], poly[i][1], poly[j][0], poly[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

// ---------- pickup ----------

func (c Config) pickup(d Destination) []Option {
	var out []Option
	for _, loc := range c.Locations {
		if !loc.Pickup {
			continue
		}
		id := loc.ID
		o := Option{Kind: KindPickup, Title: loc.Name, Price: 0, Description: loc.PickupInstructions, ReadyTime: loc.PickupReadyTime,
			LocationID: &id, Address: loc.AddressLines, Handle: handle(KindPickup, 0, id)}
		if loc.Lat != nil && loc.Lng != nil && d.Lat != nil && d.Lng != nil {
			km := math.Round(haversineKm(*loc.Lat, *loc.Lng, *d.Lat, *d.Lng)*10) / 10
			o.DistanceKm = &km
		}
		out = append(out, o)
	}
	// Nearest first when distances are known.
	slices.SortStableFunc(out, func(a, b Option) int {
		switch {
		case a.DistanceKm == nil || b.DistanceKm == nil:
			return 0
		case *a.DistanceKm < *b.DistanceKm:
			return -1
		case *a.DistanceKm > *b.DistanceKm:
			return 1
		}
		return 0
	})
	return out
}

// handle identifies an option and its price: checkout stores it and the
// order is only placed if the same handle is still offered (specs 14 §6).
func handle(kind Kind, price int64, ids ...uuid.UUID) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%d", kind, price)
	for _, id := range ids {
		h.Write(id[:])
	}
	return string(kind) + "-" + hex.EncodeToString(h.Sum(nil))[:16]
}

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
