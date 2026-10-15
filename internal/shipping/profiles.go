package shipping

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

const (
	maxGroups        = 20
	maxZonesPerGroup = 100
	maxRatesPerZone  = 50
)

var (
	countryCode = regexp.MustCompile(`^[A-Z]{2}$`)
	transits    = map[string]bool{"": true, "economy": true, "standard": true, "express": true}
)

// ---------- views ----------

type RateView struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Type        RateType  `json:"type"`
	Price       string    `json:"price"`
	Min         *string   `json:"min"` // price_based: amount; weight_based: kg
	Max         *string   `json:"max"`
	FreeOver    *string   `json:"free_over"`
	Transit     string    `json:"transit"`
	Description string    `json:"description"`
	// Courier-calculated rates.
	Carrier        string  `json:"carrier,omitempty"`
	CarrierService string  `json:"carrier_service,omitempty"`
	MarkupPercent  string  `json:"markup_percent,omitempty"`
	MarkupFixed    string  `json:"markup_fixed,omitempty"`
	Fallback       *string `json:"fallback,omitempty"`
}

type ZoneView struct {
	ID        uuid.UUID    `json:"id"`
	Name      string       `json:"name"`
	Countries []CountrySel `json:"countries"`
	Rates     []RateView   `json:"rates"`
}

type LocationRef struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Active bool      `json:"is_active"`
}

type GroupView struct {
	ID          uuid.UUID     `json:"id"`
	LocationIDs []uuid.UUID   `json:"location_ids"`
	Locations   []LocationRef `json:"locations"`
	Zones       []ZoneView    `json:"zones"`
}

type ProfileView struct {
	ID            uuid.UUID   `json:"id"`
	Name          string      `json:"name"`
	IsDefault     bool        `json:"is_default"`
	ProductsCount int         `json:"products_count"`
	VariantsCount int         `json:"variants_count"`
	Groups        []GroupView `json:"groups"`
	Currency      string      `json:"currency"`
	UpdatedAt     time.Time   `json:"updated_at"`
	Version       int32       `json:"version"`
}

// ProfileSummary is one card on Settings > Shipping and delivery.
type ProfileSummary struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	IsDefault      bool      `json:"is_default"`
	ProductsCount  int       `json:"products_count"`
	VariantsCount  int       `json:"variants_count"`
	LocationsCount int       `json:"locations_count"`
	Zones          []string  `json:"zones"`
	RatesCount     int       `json:"rates_count"`
	Version        int32     `json:"version"`
}

// ---------- loading ----------

type profileRow struct {
	ID        uuid.UUID
	Name      string
	IsDefault bool
	UpdatedAt time.Time
	Version   int32
}

type tree struct {
	profiles []profileRow
	groups   map[uuid.UUID][]GroupView // by profile
	engine   []Profile
}

// loadTree reads profiles (all, or one) with their groups, zones and rates.
func (s *Service) loadTree(ctx context.Context, tx db.TenantTx, only *uuid.UUID) (tree, error) {
	cur := current(ctx).Currency
	t := tree{groups: map[uuid.UUID][]GroupView{}}
	rows, err := tx.Query(ctx, `SELECT id, name, is_default, updated_at, version FROM shipping_profiles
		WHERE $1::uuid IS NULL OR id = $1 ORDER BY is_default DESC, created_at, id`, only)
	if err != nil {
		return t, err
	}
	if t.profiles, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (profileRow, error) {
		var p profileRow
		return p, r.Scan(&p.ID, &p.Name, &p.IsDefault, &p.UpdatedAt, &p.Version)
	}); err != nil {
		return t, err
	}
	locNames := map[uuid.UUID]LocationRef{}
	locs, err := s.inventory.LocationsIn(ctx, tx)
	if err != nil {
		return t, err
	}
	for _, l := range locs {
		locNames[l.ID] = LocationRef{ID: l.ID, Name: l.Name, Active: l.Active}
	}

	type gRow struct {
		GroupView
		profile uuid.UUID
	}
	grows, err := tx.Query(ctx, `SELECT id, profile_id, location_ids FROM shipping_location_groups
		WHERE $1::uuid IS NULL OR profile_id = $1 ORDER BY position, id`, only)
	if err != nil {
		return t, err
	}
	groups, err := pgx.CollectRows(grows, func(r pgx.CollectableRow) (gRow, error) {
		var g gRow
		err := r.Scan(&g.ID, &g.profile, &g.LocationIDs)
		g.Locations, g.Zones = []LocationRef{}, []ZoneView{}
		if g.LocationIDs == nil {
			g.LocationIDs = []uuid.UUID{}
		}
		for _, id := range g.LocationIDs {
			if l, ok := locNames[id]; ok {
				g.Locations = append(g.Locations, l)
			}
		}
		return g, err
	})
	if err != nil {
		return t, err
	}
	zrows, err := tx.Query(ctx, `SELECT z.id, z.location_group_id, z.name, z.countries FROM shipping_zones z
		JOIN shipping_location_groups g ON g.store_id = z.store_id AND g.id = z.location_group_id
		WHERE $1::uuid IS NULL OR g.profile_id = $1 ORDER BY z.position, z.id`, only)
	if err != nil {
		return t, err
	}
	type zRow struct {
		ZoneView
		group uuid.UUID
	}
	zones, err := pgx.CollectRows(zrows, func(r pgx.CollectableRow) (zRow, error) {
		var z zRow
		var raw []byte
		err := r.Scan(&z.ID, &z.group, &z.Name, &raw)
		if err == nil {
			err = json.Unmarshal(raw, &z.Countries)
		}
		for i := range z.Countries {
			if z.Countries[i].Provinces == nil {
				z.Countries[i].Provinces = []string{}
			}
		}
		z.Rates = []RateView{}
		return z, err
	})
	if err != nil {
		return t, err
	}
	rrows, err := tx.Query(ctx, `SELECT r.id, r.zone_id, r.name, r.type, r.price, r.min_value, r.max_value, r.free_over, r.transit, r.description,
		coalesce(r.carrier, ''), r.carrier_service, r.markup_percent, r.markup_fixed, r.carrier_fallback
		FROM shipping_rates r JOIN shipping_zones z ON z.store_id = r.store_id AND z.id = r.zone_id
		JOIN shipping_location_groups g ON g.store_id = z.store_id AND g.id = z.location_group_id
		WHERE $1::uuid IS NULL OR g.profile_id = $1 ORDER BY r.position, r.id`, only)
	if err != nil {
		return t, err
	}
	type rRow struct {
		Rate
		zone uuid.UUID
	}
	rates, err := pgx.CollectRows(rrows, func(r pgx.CollectableRow) (rRow, error) {
		var x rRow
		var c CarrierRate
		err := r.Scan(&x.ID, &x.zone, &x.Name, &x.Type, &x.Price, &x.Min, &x.Max, &x.FreeOver, &x.Transit, &x.Description,
			&c.Carrier, &c.Service, &c.MarkupBps, &c.MarkupFixed, &c.Fallback)
		if x.Type == RateCarrier {
			x.Carrier = &c
		}
		return x, err
	})
	if err != nil {
		return t, err
	}

	// Assemble views and engine config side by side.
	ratesByZone := map[uuid.UUID][]Rate{}
	for _, r := range rates {
		ratesByZone[r.zone] = append(ratesByZone[r.zone], r.Rate)
	}
	zonesByGroup := map[uuid.UUID][]zRow{}
	for _, z := range zones {
		zonesByGroup[z.group] = append(zonesByGroup[z.group], z)
	}
	engineGroups := map[uuid.UUID][]Group{}
	for _, g := range groups {
		eg := Group{ID: g.ID, LocationIDs: g.LocationIDs}
		for _, z := range zonesByGroup[g.ID] {
			ez := Zone{ID: z.ID, Name: z.Name, Countries: z.Countries, Rates: ratesByZone[z.ID]}
			for _, r := range ratesByZone[z.ID] {
				z.Rates = append(z.Rates, rateView(r, cur))
			}
			g.Zones = append(g.Zones, z.ZoneView)
			eg.Zones = append(eg.Zones, ez)
		}
		t.groups[g.profile] = append(t.groups[g.profile], g.GroupView)
		engineGroups[g.profile] = append(engineGroups[g.profile], eg)
	}
	for _, p := range t.profiles {
		t.engine = append(t.engine, Profile{ID: p.ID, Name: p.Name, Default: p.IsDefault, Groups: engineGroups[p.ID]})
	}
	return t, nil
}

func rateView(r Rate, currency string) RateView {
	v := RateView{ID: r.ID, Name: r.Name, Type: r.Type, Price: decimal(r.Price, currency), FreeOver: optDecimal(r.FreeOver, currency),
		Transit: r.Transit, Description: r.Description}
	switch r.Type {
	case RatePriceBased:
		v.Min, v.Max = optDecimal(r.Min, currency), optDecimal(r.Max, currency)
	case RateWeightBased:
		v.Min, v.Max = kg(r.Min), kg(r.Max)
	case RateCarrier:
		if c := r.Carrier; c != nil {
			v.Carrier, v.CarrierService, v.Fallback = c.Carrier, c.Service, optDecimal(c.Fallback, currency)
			v.MarkupPercent = strconv.FormatFloat(float64(c.MarkupBps)/100, 'f', -1, 64)
			v.MarkupFixed = decimal(c.MarkupFixed, currency)
		}
	case RateFlat: // no conditions
	}
	return v
}

// CarrierNames are the couriers a rate can quote from (14 §4).
var CarrierNames = map[string]bool{"aramex": true, "dhl_express": true, "nbox": true}

// counts returns products and variants per profile (the General profile has
// everything not in a custom one).
func counts(ctx context.Context, tx db.TenantTx) (map[uuid.UUID][2]int, error) {
	out := map[uuid.UUID][2]int{}
	rows, err := tx.Query(ctx, `
		SELECT coalesce(spv.profile_id, (SELECT id FROM shipping_profiles WHERE is_default)) AS profile,
		       count(DISTINCT v.product_id), count(*)
		FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id AND p.deleted_at IS NULL
		LEFT JOIN shipping_profile_variants spv ON spv.store_id = v.store_id AND spv.variant_id = v.id
		GROUP BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id *uuid.UUID
		var products, variants int
		if err := rows.Scan(&id, &products, &variants); err != nil {
			return nil, err
		}
		if id != nil {
			out[*id] = [2]int{products, variants}
		}
	}
	return out, rows.Err()
}

// ---------- read ----------

func (s *Service) Profiles(ctx context.Context) ([]ProfileSummary, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	out := []ProfileSummary{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := s.loadTree(ctx, tx, nil)
		if err != nil {
			return err
		}
		c, err := counts(ctx, tx)
		if err != nil {
			return err
		}
		for _, p := range t.profiles {
			sum := ProfileSummary{ID: p.ID, Name: p.Name, IsDefault: p.IsDefault, ProductsCount: c[p.ID][0], VariantsCount: c[p.ID][1],
				Zones: []string{}, Version: p.Version}
			for _, g := range t.groups[p.ID] {
				sum.LocationsCount += len(g.Locations)
				for _, z := range g.Zones {
					sum.Zones = append(sum.Zones, z.Name)
					sum.RatesCount += len(z.Rates)
				}
			}
			out = append(out, sum)
		}
		return nil
	})
	return out, err
}

func (s *Service) Profile(ctx context.Context, id uuid.UUID) (ProfileView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return ProfileView{}, err
	}
	var out ProfileView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.profileView(ctx, tx, id)
		return err
	})
	return out, err
}

func (s *Service) profileView(ctx context.Context, tx db.TenantTx, id uuid.UUID) (ProfileView, error) {
	t, err := s.loadTree(ctx, tx, &id)
	if err != nil {
		return ProfileView{}, err
	}
	if len(t.profiles) == 0 {
		return ProfileView{}, ErrProfileNotFound
	}
	c, err := counts(ctx, tx)
	if err != nil {
		return ProfileView{}, err
	}
	p := t.profiles[0]
	v := ProfileView{ID: p.ID, Name: p.Name, IsDefault: p.IsDefault, ProductsCount: c[p.ID][0], VariantsCount: c[p.ID][1],
		Groups: t.groups[p.ID], Currency: current(ctx).Currency, UpdatedAt: p.UpdatedAt, Version: p.Version}
	if v.Groups == nil {
		v.Groups = []GroupView{}
	}
	return v, nil
}

// ---------- write ----------

type RateInput struct {
	ID          *uuid.UUID `json:"id"`
	Name        string     `json:"name"`
	Type        RateType   `json:"type"`
	Price       string     `json:"price"`
	Min         *string    `json:"min"`
	Max         *string    `json:"max"`
	FreeOver    *string    `json:"free_over"`
	Transit     string     `json:"transit"`
	Description string     `json:"description"`
	// Courier-calculated rates.
	Carrier        string  `json:"carrier"`
	CarrierService string  `json:"carrier_service"`
	MarkupPercent  string  `json:"markup_percent"`
	MarkupFixed    string  `json:"markup_fixed"`
	Fallback       *string `json:"fallback"`
}

type ZoneInput struct {
	ID        *uuid.UUID   `json:"id"`
	Name      string       `json:"name"`
	Countries []CountrySel `json:"countries"`
	Rates     []RateInput  `json:"rates"`
}

type GroupInput struct {
	ID          *uuid.UUID  `json:"id"`
	LocationIDs []uuid.UUID `json:"location_ids"`
	Zones       []ZoneInput `json:"zones"`
}

type ProfileInput struct {
	Name    string       `json:"name"`
	Groups  []GroupInput `json:"groups"`
	Version int32        `json:"version"`
}

// validate checks and normalizes a profile (zones don't overlap within a
// location group; a location is in one group).
func (in *ProfileInput) validate(currency string, locations map[uuid.UUID]bool) ([]Group, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 255 {
		return nil, fieldErr("name", "required", "Enter a profile name.")
	}
	if len(in.Groups) == 0 || len(in.Groups) > maxGroups {
		return nil, fieldErr("groups", "invalid", fmt.Sprintf("Ship from 1 to %d location groups.", maxGroups))
	}
	usedLoc := map[uuid.UUID]bool{}
	out := make([]Group, len(in.Groups))
	for gi, g := range in.Groups {
		gf := fmt.Sprintf("groups[%d]", gi)
		if len(g.LocationIDs) == 0 {
			return nil, fieldErr(gf+".location_ids", "required", "Choose at least one location to ship from.")
		}
		for _, id := range g.LocationIDs {
			if !locations[id] {
				return nil, fieldErr(gf+".location_ids", "unknown", "A location doesn't exist any more.")
			}
			if usedLoc[id] {
				return nil, fieldErr(gf+".location_ids", "duplicate", "A location can be in only one group of a profile.")
			}
			usedLoc[id] = true
		}
		if len(g.Zones) > maxZonesPerGroup {
			return nil, fieldErr(gf+".zones", "too_many", fmt.Sprintf("Add at most %d zones.", maxZonesPerGroup))
		}
		eg := Group{LocationIDs: g.LocationIDs}
		names := map[string]bool{}
		// Within a group a country is in one zone, or its regions are split
		// between zones without overlap (Shopify).
		type cover struct {
			zone      string
			whole     bool
			provinces map[string]bool
		}
		covered := map[string]*cover{}
		for zi, z := range g.Zones {
			zf := fmt.Sprintf("%s.zones[%d]", gf, zi)
			z.Name = strings.TrimSpace(z.Name)
			if z.Name == "" || len([]rune(z.Name)) > 255 {
				return nil, fieldErr(zf+".name", "required", "Enter a zone name.")
			}
			if names[strings.ToLower(z.Name)] {
				return nil, fieldErr(zf+".name", "duplicate", "Another zone has this name.")
			}
			names[strings.ToLower(z.Name)] = true
			if len(z.Countries) == 0 {
				return nil, fieldErr(zf+".countries", "required", "Choose the countries and regions of this zone.")
			}
			ez := Zone{Name: z.Name}
			for _, c := range z.Countries {
				c.Code = strings.ToUpper(strings.TrimSpace(c.Code))
				if c.Code != "*" && !countryCode.MatchString(c.Code) {
					return nil, fieldErr(zf+".countries", "invalid", "Unknown country code: "+c.Code+".")
				}
				provs := []string{}
				for _, p := range c.Provinces {
					if p = strings.TrimSpace(p); p != "" && len(p) <= 100 && !slices.Contains(provs, p) {
						provs = append(provs, p)
					}
				}
				if c.Code == "*" && len(provs) > 0 {
					return nil, fieldErr(zf+".countries", "invalid", "Rest of world has no regions.")
				}
				c.Provinces = provs
				if have, ok := covered[c.Code]; ok {
					clash := have.whole || len(provs) == 0
					for _, p := range provs {
						clash = clash || have.provinces[strings.ToLower(p)]
					}
					if clash {
						return nil, fieldErr(zf+".countries", "overlap", fmt.Sprintf("%s is already in the zone %q.", c.Code, have.zone))
					}
				} else {
					covered[c.Code] = &cover{zone: z.Name, provinces: map[string]bool{}}
				}
				covered[c.Code].whole = len(provs) == 0
				for _, p := range provs {
					covered[c.Code].provinces[strings.ToLower(p)] = true
				}
				ez.Countries = append(ez.Countries, c)
			}
			if len(z.Rates) > maxRatesPerZone {
				return nil, fieldErr(zf+".rates", "too_many", fmt.Sprintf("Add at most %d rates to a zone.", maxRatesPerZone))
			}
			for ri, r := range z.Rates {
				er, err := r.validate(fmt.Sprintf("%s.rates[%d]", zf, ri), currency)
				if err != nil {
					return nil, err
				}
				ez.Rates = append(ez.Rates, er)
			}
			eg.Zones = append(eg.Zones, ez)
		}
		out[gi] = eg
	}
	return out, nil
}

func (r RateInput) validate(f, currency string) (Rate, error) {
	out := Rate{Name: strings.TrimSpace(r.Name), Type: r.Type, Transit: r.Transit, Description: strings.TrimSpace(r.Description)}
	if out.Type == "" {
		out.Type = RateFlat
	}
	var err error
	switch {
	case out.Name == "" || len([]rune(out.Name)) > 255:
		return out, fieldErr(f+".name", "required", "Enter a rate name customers will see.")
	case !transits[out.Transit]:
		return out, fieldErr(f+".transit", "invalid", "Choose a transit time.")
	case len([]rune(out.Description)) > 255:
		return out, fieldErr(f+".description", "too_long", "Keep the description under 255 characters.")
	}
	if out.Price, err = parseMoney(f+".price", cmpOr(r.Price, "0"), currency); err != nil {
		return out, err
	}
	if out.FreeOver, err = parseOptMoney(f+".free_over", r.FreeOver, currency); err != nil {
		return out, err
	}
	if out.FreeOver != nil && *out.FreeOver == 0 {
		out.FreeOver = nil
	}
	switch out.Type {
	case RateFlat:
	case RatePriceBased:
		if out.Min, err = parseOptMoney(f+".min", r.Min, currency); err != nil {
			return out, err
		}
		if out.Max, err = parseOptMoney(f+".max", r.Max, currency); err != nil {
			return out, err
		}
	case RateWeightBased:
		if out.Min, err = parseKg(f+".min", r.Min); err != nil {
			return out, err
		}
		if out.Max, err = parseKg(f+".max", r.Max); err != nil {
			return out, err
		}
	case RateCarrier:
		c := CarrierRate{Carrier: r.Carrier, Service: strings.TrimSpace(r.CarrierService)}
		if !CarrierNames[c.Carrier] {
			return out, fieldErr(f+".carrier", "invalid", "Choose a courier.")
		}
		if len(c.Service) > 40 {
			return out, fieldErr(f+".carrier_service", "invalid", "Choose one of the courier's services.")
		}
		if v := strings.TrimSpace(r.MarkupPercent); v != "" {
			p, perr := strconv.ParseFloat(v, 64)
			if perr != nil || p < -50 || p > 500 {
				return out, fieldErr(f+".markup_percent", "invalid", "Enter a percentage from -50 to 500.")
			}
			c.MarkupBps = int64(math.Round(p * 100))
		}
		if strings.TrimSpace(r.MarkupFixed) != "" {
			if c.MarkupFixed, err = parseMoney(f+".markup_fixed", r.MarkupFixed, currency); err != nil {
				return out, err
			}
		}
		if c.Fallback, err = parseOptMoney(f+".fallback", r.Fallback, currency); err != nil {
			return out, err
		}
		out.Price, out.Carrier = 0, &c
	default:
		return out, fieldErr(f+".type", "invalid", "Rates are flat, based on order price, based on weight, or calculated by a courier.")
	}
	if out.Type != RateFlat && out.Type != RateCarrier && out.Min == nil && out.Max == nil {
		return out, fieldErr(f+".min", "required", "Enter a minimum, a maximum, or both.")
	}
	if out.Min != nil && out.Max != nil && *out.Min > *out.Max {
		return out, fieldErr(f+".max", "invalid", "The maximum is below the minimum.")
	}
	return out, nil
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func (s *Service) locationSet(ctx context.Context, tx db.TenantTx) (map[uuid.UUID]bool, error) {
	locs, err := s.inventory.LocationsIn(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID]bool{}
	for _, l := range locs {
		out[l.ID] = true
	}
	return out, nil
}

// UpdateProfile saves the profile page: name, location groups, zones and
// rates as a whole (ids of kept rows are preserved).
func (s *Service) UpdateProfile(ctx context.Context, id uuid.UUID, in ProfileInput) (ProfileView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return ProfileView{}, err
	}
	var out ProfileView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var p profileRow
		err := tx.QueryRow(ctx, `SELECT id, name, is_default, updated_at, version FROM shipping_profiles WHERE id = $1 FOR UPDATE`, id).
			Scan(&p.ID, &p.Name, &p.IsDefault, &p.UpdatedAt, &p.Version)
		if noRows(err) {
			return ErrProfileNotFound
		}
		if err != nil {
			return err
		}
		if in.Version != p.Version {
			return ErrVersionConflict
		}
		if p.IsDefault {
			in.Name = p.Name // the General profile keeps its name
		}
		locs, err := s.locationSet(ctx, tx)
		if err != nil {
			return err
		}
		groups, err := in.validate(current(ctx).Currency, locs)
		if err != nil {
			return err
		}
		before, err := s.profileView(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := s.replaceTree(ctx, tx, id, in, groups, before); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE shipping_profiles SET name = $2, version = version + 1 WHERE id = $1`, id, in.Name); err != nil {
			return err
		}
		if out, err = s.profileView(ctx, tx, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "shipping_profile.updated", ResourceType: "shipping_profile", ResourceID: id.String(),
			Changes: audit.Diff(before, out)})
	})
	return out, err
}

// replaceTree rewrites groups, zones and rates. Input ids are kept when they
// belonged to this profile, otherwise new ones are made.
func (s *Service) replaceTree(ctx context.Context, tx db.TenantTx, profileID uuid.UUID, in ProfileInput, groups []Group, before ProfileView) error {
	own := map[uuid.UUID]bool{}
	for _, g := range before.Groups {
		own[g.ID] = true
		for _, z := range g.Zones {
			own[z.ID] = true
			for _, r := range z.Rates {
				own[r.ID] = true
			}
		}
	}
	keep := func(id *uuid.UUID) uuid.UUID {
		if id != nil && own[*id] {
			delete(own, *id) // an id is used once
			return *id
		}
		return ids.New()
	}
	if _, err := tx.Exec(ctx, `DELETE FROM shipping_location_groups WHERE profile_id = $1`, profileID); err != nil {
		return err
	}
	sid := tx.StoreID()
	for gi, g := range in.Groups {
		gid := keep(g.ID)
		if _, err := tx.Exec(ctx, `INSERT INTO shipping_location_groups (store_id, id, profile_id, location_ids, position) VALUES ($1, $2, $3, $4, $5)`,
			sid, gid, profileID, groups[gi].LocationIDs, gi); err != nil {
			return err
		}
		for zi, z := range g.Zones {
			zid := keep(z.ID)
			ez := groups[gi].Zones[zi]
			countries, _ := json.Marshal(ez.Countries)
			if _, err := tx.Exec(ctx, `INSERT INTO shipping_zones (store_id, id, location_group_id, name, countries, position) VALUES ($1, $2, $3, $4, $5, $6)`,
				sid, zid, gid, ez.Name, countries, zi); err != nil {
				return err
			}
			for ri, r := range z.Rates {
				er := ez.Rates[ri]
				c := CarrierRate{}
				var carrier *string
				if er.Carrier != nil {
					c, carrier = *er.Carrier, &er.Carrier.Carrier
				}
				if _, err := tx.Exec(ctx, `INSERT INTO shipping_rates (store_id, id, zone_id, name, type, price, min_value, max_value, free_over, transit, description,
					position, carrier, carrier_service, markup_percent, markup_fixed, carrier_fallback)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
					sid, keep(r.ID), zid, er.Name, er.Type, er.Price, er.Min, er.Max, er.FreeOver, er.Transit, er.Description, ri,
					carrier, c.Service, c.MarkupBps, c.MarkupFixed, c.Fallback); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

type CreateProfileInput struct {
	Name       string      `json:"name"`
	ProductIDs []uuid.UUID `json:"product_ids"`
	VariantIDs []uuid.UUID `json:"variant_ids"`
}

// CreateProfile makes a custom profile shipping from every active location
// (zones are added on its page, as in Shopify).
func (s *Service) CreateProfile(ctx context.Context, in CreateProfileInput) (ProfileView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return ProfileView{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 255 {
		return ProfileView{}, fieldErr("name", "required", "Enter a profile name.")
	}
	var out ProfileView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shipping_profiles`).Scan(&n); err != nil {
			return err
		}
		if n >= 100 {
			return errs.Invalid("too_many_profiles", "A store can have at most 100 shipping profiles.")
		}
		id, gid := ids.New(), ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO shipping_profiles (store_id, id, name) VALUES ($1, $2, $3)`, tx.StoreID(), id, in.Name); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO shipping_location_groups (store_id, id, profile_id, location_ids)
			VALUES ($1, $2, $3, coalesce((SELECT array_agg(id ORDER BY position) FROM locations WHERE is_active), '{}'))`, tx.StoreID(), gid, id); err != nil {
			return err
		}
		if _, err := s.moveVariants(ctx, tx, id, false, in.ProductIDs, in.VariantIDs); err != nil {
			return err
		}
		var err error
		if out, err = s.profileView(ctx, tx, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "shipping_profile.created", ResourceType: "shipping_profile", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name, "variants": out.VariantsCount}})
	})
	return out, err
}

func (s *Service) DeleteProfile(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var name string
		var def bool
		err := tx.QueryRow(ctx, `SELECT name, is_default FROM shipping_profiles WHERE id = $1 FOR UPDATE`, id).Scan(&name, &def)
		if noRows(err) {
			return ErrProfileNotFound
		}
		if err != nil {
			return err
		}
		if def {
			return errs.Conflict("default_profile", "The General profile can't be deleted.")
		}
		// Its products go back to the General profile (membership cascades).
		if _, err := tx.Exec(ctx, `DELETE FROM shipping_profiles WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "shipping_profile.deleted", ResourceType: "shipping_profile", ResourceID: id.String(),
			Metadata: map[string]any{"name": name}})
	})
}

// ---------- products of a profile ----------

type ProfileProduct struct {
	ID            uuid.UUID `json:"id"`
	Title         string    `json:"title"`
	Image         string    `json:"image,omitempty"`
	VariantsIn    int       `json:"variants_in_profile"`
	VariantsTotal int       `json:"variants_total"`
}

type MembershipInput struct {
	ProductIDs []uuid.UUID `json:"product_ids"`
	VariantIDs []uuid.UUID `json:"variant_ids"`
}

// ProfileProducts lists the products with variants in a custom profile
// (the General profile is "everything else": its page shows a count only).
func (s *Service) ProfileProducts(ctx context.Context, id uuid.UUID, q string, limit int) ([]ProfileProduct, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 250 {
		limit = 250
	}
	out := []ProfileProduct{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `
			SELECT p.id, p.title, count(spv.variant_id),
			       (SELECT count(*) FROM variants v2 WHERE v2.store_id = p.store_id AND v2.product_id = p.id)
			FROM shipping_profile_variants spv
			JOIN variants v ON v.store_id = spv.store_id AND v.id = spv.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id AND p.deleted_at IS NULL
			WHERE spv.profile_id = $1 AND ($2 = '' OR p.title ILIKE '%' || $2 || '%')
			GROUP BY p.store_id, p.id, p.title ORDER BY lower(p.title), p.id LIMIT $3`, id, strings.TrimSpace(q), limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProfileProduct, error) {
			var p ProfileProduct
			return p, r.Scan(&p.ID, &p.Title, &p.VariantsIn, &p.VariantsTotal)
		})
		if out == nil {
			out = []ProfileProduct{}
		}
		return err
	})
	return out, err
}

// ChangeProducts moves products (all their variants) and variants into a
// custom profile, or out of it (back to General).
func (s *Service) ChangeProducts(ctx context.Context, id uuid.UUID, in MembershipInput, remove bool) (int, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return 0, err
	}
	if len(in.ProductIDs)+len(in.VariantIDs) == 0 || len(in.ProductIDs) > 250 || len(in.VariantIDs) > 2000 {
		return 0, fieldErr("product_ids", "invalid", "Choose 1 to 250 products.")
	}
	var n int
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var def bool
		err := tx.QueryRow(ctx, `SELECT is_default FROM shipping_profiles WHERE id = $1 FOR UPDATE`, id).Scan(&def)
		if noRows(err) {
			return ErrProfileNotFound
		}
		if err != nil {
			return err
		}
		if def {
			return errs.Conflict("default_profile", "Products are in the General profile unless they're in another profile: add them to a custom profile instead.")
		}
		// Membership isn't part of the profile document: no version bump, so
		// an open profile page can still save its zones and rates.
		if n, err = s.moveVariants(ctx, tx, id, remove, in.ProductIDs, in.VariantIDs); err != nil {
			return err
		}
		action := "shipping_profile.products_added"
		if remove {
			action = "shipping_profile.products_removed"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "shipping_profile", ResourceID: id.String(),
			Metadata: map[string]any{"variants": n}})
	})
	return n, err
}

func (s *Service) moveVariants(ctx context.Context, tx db.TenantTx, profile uuid.UUID, remove bool, products, variants []uuid.UUID) (int, error) {
	if len(products)+len(variants) == 0 {
		return 0, nil
	}
	if products == nil {
		products = []uuid.UUID{}
	}
	if variants == nil {
		variants = []uuid.UUID{}
	}
	sel := `SELECT v.id FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id AND p.deleted_at IS NULL
		WHERE v.product_id = ANY($1::uuid[]) OR v.id = ANY($2::uuid[])`
	var tag interface{ RowsAffected() int64 }
	var err error
	if remove {
		tag, err = tx.Exec(ctx, `DELETE FROM shipping_profile_variants WHERE profile_id = $3 AND variant_id IN (`+sel+`)`, products, variants, profile)
	} else {
		// A variant is in one custom profile: adding moves it here.
		tag, err = tx.Exec(ctx, `INSERT INTO shipping_profile_variants (store_id, profile_id, variant_id)
			SELECT $4, $3, id FROM (`+sel+`) x
			ON CONFLICT (store_id, variant_id) DO UPDATE SET profile_id = EXCLUDED.profile_id`, products, variants, profile, tx.StoreID())
	}
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
