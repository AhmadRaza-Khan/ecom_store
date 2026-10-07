package shipping

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

const maxAreas = 50

// ---------- views ----------

type LocationInfo struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Country   string    `json:"country"`
	Address   []string  `json:"address"`
	Latitude  *float64  `json:"latitude"`
	Longitude *float64  `json:"longitude"`
	Active    bool      `json:"is_active"`
}

type AreaView struct {
	ID       uuid.UUID    `json:"id"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	RadiusKm *string      `json:"radius_km"`
	Polygon  [][2]float64 `json:"polygon"`
	Codes    []string     `json:"codes"`
	Price    string       `json:"price"`
	MinOrder string       `json:"min_order"`
	FreeOver *string      `json:"free_over"`
}

type LocalDeliveryView struct {
	Location     LocationInfo `json:"location"`
	Enabled      bool         `json:"enabled"`
	Instructions string       `json:"instructions"`
	Schedule     Schedule     `json:"schedule"`
	Areas        []AreaView   `json:"areas"`
	Currency     string       `json:"currency"`
	Version      int32        `json:"version"`
}

type LocalDeliverySummary struct {
	Location   LocationInfo `json:"location"`
	Enabled    bool         `json:"enabled"`
	AreasCount int          `json:"areas_count"`
}

func locationInfo(l inventory.Location) LocationInfo {
	lines := l.Address.Lines("en", func(c string) string { return c })
	if lines == nil {
		lines = []string{} // a location without an address yet
	}
	return LocationInfo{ID: l.ID, Name: l.Name, Country: l.Address.CountryCode, Latitude: l.Address.Latitude, Longitude: l.Address.Longitude,
		Active: l.Active, Address: lines}
}

type areaRow struct {
	LocalArea
	location uuid.UUID
}

func loadAreas(ctx context.Context, tx db.TenantTx, location *uuid.UUID) ([]areaRow, error) {
	rows, err := tx.Query(ctx, `SELECT id, location_id, name, kind, coalesce(radius_m, 0), polygon, codes, price, min_order, free_over
		FROM local_delivery_areas WHERE $1::uuid IS NULL OR location_id = $1 ORDER BY position, id`, location)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (areaRow, error) {
		var a areaRow
		var poly []byte
		err := r.Scan(&a.ID, &a.location, &a.Name, &a.Kind, &a.RadiusM, &poly, &a.Codes, &a.Price, &a.MinOrder, &a.FreeOver)
		if err == nil && len(poly) > 0 {
			err = json.Unmarshal(poly, &a.Polygon)
		}
		return a, err
	})
}

func areaView(a LocalArea, currency string) AreaView {
	v := AreaView{ID: a.ID, Name: a.Name, Kind: a.Kind, Polygon: a.Polygon, Codes: a.Codes, Price: decimal(a.Price, currency),
		MinOrder: decimal(a.MinOrder, currency), FreeOver: optDecimal(a.FreeOver, currency)}
	if v.Polygon == nil {
		v.Polygon = [][2]float64{}
	}
	if v.Codes == nil {
		v.Codes = []string{}
	}
	if a.Kind == "radius" {
		km := strconv.FormatFloat(float64(a.RadiusM)/1000, 'f', -1, 64)
		v.RadiusKm = &km
	}
	return v
}

type deliveryRow struct {
	enabled      bool
	instructions string
	schedule     Schedule
	version      int32
}

func loadDelivery(ctx context.Context, tx db.TenantTx) (map[uuid.UUID]deliveryRow, error) {
	rows, err := tx.Query(ctx, `SELECT location_id, enabled, instructions, schedule, version FROM local_delivery_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]deliveryRow{}
	for rows.Next() {
		var id uuid.UUID
		var d deliveryRow
		var raw []byte
		if err := rows.Scan(&id, &d.enabled, &d.instructions, &raw, &d.version); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &d.schedule); err != nil {
			return nil, err
		}
		d.schedule.Normalize()
		out[id] = d
	}
	return out, rows.Err()
}

// ---------- read ----------

func (s *Service) LocalDeliveryList(ctx context.Context) ([]LocalDeliverySummary, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	out := []LocalDeliverySummary{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		locs, err := s.inventory.LocationsIn(ctx, tx)
		if err != nil {
			return err
		}
		del, err := loadDelivery(ctx, tx)
		if err != nil {
			return err
		}
		areas, err := loadAreas(ctx, tx, nil)
		if err != nil {
			return err
		}
		n := map[uuid.UUID]int{}
		for _, a := range areas {
			n[a.location]++
		}
		for _, l := range locs {
			out = append(out, LocalDeliverySummary{Location: locationInfo(l), Enabled: del[l.ID].enabled && l.Active, AreasCount: n[l.ID]})
		}
		return nil
	})
	return out, err
}

func (s *Service) LocalDelivery(ctx context.Context, locationID uuid.UUID) (LocalDeliveryView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return LocalDeliveryView{}, err
	}
	var out LocalDeliveryView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.localDeliveryView(ctx, tx, locationID)
		return err
	})
	return out, err
}

func (s *Service) localDeliveryView(ctx context.Context, tx db.TenantTx, locationID uuid.UUID) (LocalDeliveryView, error) {
	locs, err := s.inventory.LocationsIn(ctx, tx)
	if err != nil {
		return LocalDeliveryView{}, err
	}
	var loc *inventory.Location
	for i := range locs {
		if locs[i].ID == locationID {
			loc = &locs[i]
		}
	}
	if loc == nil {
		return LocalDeliveryView{}, inventory.ErrLocationNotFound
	}
	del, err := loadDelivery(ctx, tx)
	if err != nil {
		return LocalDeliveryView{}, err
	}
	d, ok := del[locationID]
	if !ok {
		d.schedule.Normalize()
	}
	cur := current(ctx).Currency
	out := LocalDeliveryView{Location: locationInfo(*loc), Enabled: d.enabled, Instructions: d.instructions, Schedule: d.schedule,
		Areas: []AreaView{}, Currency: cur, Version: d.version}
	areas, err := loadAreas(ctx, tx, &locationID)
	if err != nil {
		return out, err
	}
	for _, a := range areas {
		out.Areas = append(out.Areas, areaView(a.LocalArea, cur))
	}
	return out, nil
}

// ---------- write ----------

type AreaInput struct {
	ID       *uuid.UUID   `json:"id"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	RadiusKm *string      `json:"radius_km"`
	Polygon  [][2]float64 `json:"polygon"`
	Codes    []string     `json:"codes"`
	Price    string       `json:"price"`
	MinOrder string       `json:"min_order"`
	FreeOver *string      `json:"free_over"`
}

type LocalDeliveryInput struct {
	Enabled      bool        `json:"enabled"`
	Instructions string      `json:"instructions"`
	Schedule     Schedule    `json:"schedule"`
	Areas        []AreaInput `json:"areas"`
	// The location's map pin (radius areas measure from it).
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
	Version   int32    `json:"version"`
}

func (a AreaInput) validate(f, currency string) (LocalArea, error) {
	out := LocalArea{Name: strings.TrimSpace(a.Name), Kind: a.Kind}
	if out.Name == "" || len([]rune(out.Name)) > 255 {
		return out, fieldErr(f+".name", "required", "Enter a name for this delivery area.")
	}
	var err error
	switch a.Kind {
	case "radius":
		if a.RadiusKm == nil {
			return out, fieldErr(f+".radius_km", "required", "Enter a distance in km.")
		}
		km, perr := strconv.ParseFloat(strings.TrimSpace(*a.RadiusKm), 64)
		if perr != nil || km <= 0 || km > 500 {
			return out, fieldErr(f+".radius_km", "invalid", "Enter a distance from 0.1 to 500 km.")
		}
		out.RadiusM = int(math.Round(km * 1000))
	case "polygon":
		if len(a.Polygon) < 3 || len(a.Polygon) > 500 {
			return out, fieldErr(f+".polygon", "invalid", "Draw an area with at least 3 points.")
		}
		for _, p := range a.Polygon {
			if p[0] < -180 || p[0] > 180 || p[1] < -90 || p[1] > 90 {
				return out, fieldErr(f+".polygon", "invalid", "A point of the area is off the map.")
			}
		}
		out.Polygon = a.Polygon
	case "codes":
		for _, c := range a.Codes {
			if c = norm(c); c != "" && len(c) <= 20 {
				out.Codes = append(out.Codes, c)
			}
		}
		if len(out.Codes) == 0 || len(out.Codes) > 2000 {
			return out, fieldErr(f+".codes", "required", "Enter the zone numbers or postal codes of this area.")
		}
	default:
		return out, fieldErr(f+".kind", "invalid", "Areas are a distance, a drawn area, or zone/postal codes.")
	}
	if out.Price, err = parseMoney(f+".price", cmpOr(a.Price, "0"), currency); err != nil {
		return out, err
	}
	if out.MinOrder, err = parseMoney(f+".min_order", cmpOr(a.MinOrder, "0"), currency); err != nil {
		return out, err
	}
	if out.FreeOver, err = parseOptMoney(f+".free_over", a.FreeOver, currency); err != nil {
		return out, err
	}
	if out.FreeOver != nil && *out.FreeOver == 0 {
		out.FreeOver = nil
	}
	return out, nil
}

// UpdateLocalDelivery saves a location's local delivery page.
func (s *Service) UpdateLocalDelivery(ctx context.Context, locationID uuid.UUID, in LocalDeliveryInput) (LocalDeliveryView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return LocalDeliveryView{}, err
	}
	cur := current(ctx).Currency
	in.Instructions = strings.TrimSpace(in.Instructions)
	if len([]rune(in.Instructions)) > 1000 {
		return LocalDeliveryView{}, fieldErr("instructions", "too_long", "Keep instructions under 1,000 characters.")
	}
	in.Schedule.Normalize()
	if f, msg := in.Schedule.Validate(); f != "" {
		return LocalDeliveryView{}, fieldErr(f, "invalid", msg)
	}
	if len(in.Areas) > maxAreas {
		return LocalDeliveryView{}, fieldErr("areas", "too_many", fmt.Sprintf("Add at most %d delivery areas.", maxAreas))
	}
	areas := make([]LocalArea, len(in.Areas))
	for i, a := range in.Areas {
		var err error
		if areas[i], err = a.validate(fmt.Sprintf("areas[%d]", i), cur); err != nil {
			return LocalDeliveryView{}, err
		}
	}
	if in.Enabled && len(areas) == 0 {
		return LocalDeliveryView{}, fieldErr("areas", "required", "Add a delivery area to offer local delivery.")
	}
	var out LocalDeliveryView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := s.localDeliveryView(ctx, tx, locationID)
		if err != nil {
			return err
		}
		if in.Version != before.Version {
			return ErrVersionConflict
		}
		if in.Enabled && !before.Location.Active {
			return errs.Conflict("location_inactive", "Activate this location before offering local delivery from it.")
		}
		if err := s.inventory.SetCoordinates(ctx, tx, locationID, in.Latitude, in.Longitude); err != nil {
			return err
		}
		for i, a := range areas {
			if a.Kind == "radius" && in.Latitude == nil {
				return fieldErr(fmt.Sprintf("areas[%d].radius_km", i), "no_pin", "Pin the location on the map to deliver by distance.")
			}
		}
		sched, _ := json.Marshal(in.Schedule)
		tag, err := tx.Exec(ctx, `INSERT INTO local_delivery_settings (store_id, location_id, enabled, instructions, schedule)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (store_id, location_id) DO UPDATE SET enabled = $3, instructions = $4, schedule = $5,
			  version = local_delivery_settings.version + 1
			WHERE local_delivery_settings.version = $6`, tx.StoreID(), locationID, in.Enabled, in.Instructions, sched, in.Version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrVersionConflict
		}
		own := map[uuid.UUID]bool{}
		for _, a := range before.Areas {
			own[a.ID] = true
		}
		if _, err := tx.Exec(ctx, `DELETE FROM local_delivery_areas WHERE location_id = $1`, locationID); err != nil {
			return err
		}
		for i, a := range areas {
			id := ids.New()
			if in.Areas[i].ID != nil && own[*in.Areas[i].ID] {
				id = *in.Areas[i].ID
				delete(own, id)
			}
			var poly []byte
			if a.Kind == "polygon" {
				poly, _ = json.Marshal(a.Polygon)
			}
			var radius *int
			if a.Kind == "radius" {
				radius = &a.RadiusM
			}
			codes := a.Codes
			if codes == nil {
				codes = []string{}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO local_delivery_areas (store_id, id, location_id, name, kind, radius_m, polygon, codes, price, min_order, free_over, position)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
				tx.StoreID(), id, locationID, a.Name, a.Kind, radius, poly, codes, a.Price, a.MinOrder, a.FreeOver, i); err != nil {
				return err
			}
		}
		if out, err = s.localDeliveryView(ctx, tx, locationID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "local_delivery.updated", ResourceType: "location", ResourceID: locationID.String(),
			Changes: audit.Diff(before, out)})
	})
	return out, err
}

// ---------- pickup ----------

type PickupView struct {
	Location     LocationInfo `json:"location"`
	Enabled      bool         `json:"enabled"`
	ReadyTime    string       `json:"ready_time"`
	Instructions string       `json:"instructions"`
}

func (s *Service) PickupList(ctx context.Context) ([]PickupView, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	out := []PickupView{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		locs, err := s.inventory.LocationsIn(ctx, tx)
		for _, l := range locs {
			out = append(out, PickupView{Location: locationInfo(l), Enabled: l.PickupEnabled && l.Active, ReadyTime: l.PickupReadyTime,
				Instructions: l.PickupInstructions})
		}
		return err
	})
	return out, err
}

func (s *Service) UpdatePickup(ctx context.Context, locationID uuid.UUID, in inventory.PickupInput) (PickupView, error) {
	l, err := s.inventory.SetPickup(ctx, locationID, in)
	if err != nil {
		return PickupView{}, err
	}
	return PickupView{Location: locationInfo(l), Enabled: l.PickupEnabled, ReadyTime: l.PickupReadyTime, Instructions: l.PickupInstructions}, nil
}

// ---------- delivery slots ----------

func (s *Service) schedule(ctx context.Context, tx db.TenantTx, locationID uuid.UUID) (Schedule, bool, error) {
	var raw []byte
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT enabled, schedule FROM local_delivery_settings WHERE location_id = $1`, locationID).Scan(&enabled, &raw)
	if noRows(err) {
		return Schedule{}, false, nil
	}
	if err != nil {
		return Schedule{}, false, err
	}
	var sch Schedule
	if err := json.Unmarshal(raw, &sch); err != nil {
		return sch, false, err
	}
	sch.Normalize()
	return sch, enabled, nil
}

func storeNow(ctx context.Context, now time.Time) time.Time {
	if loc, err := time.LoadLocation(current(ctx).Timezone); err == nil && current(ctx).Timezone != "" {
		return now.In(loc)
	}
	return now.UTC()
}

// SlotsIn lists bookable delivery dates and slots for a location (checkout
// date picker; admin preview) inside tx.
func (s *Service) SlotsIn(ctx context.Context, tx db.TenantTx, locationID uuid.UUID, now time.Time) ([]DayAvailability, error) {
	sch, enabled, err := s.schedule(ctx, tx, locationID)
	if err != nil || !enabled || len(sch.Slots) == 0 {
		return []DayAvailability{}, err
	}
	now = storeNow(ctx, now)
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	rows, err := tx.Query(ctx, `SELECT day, slot_key, booked FROM delivery_slot_capacity WHERE location_id = $1 AND day >= $2 AND day < $3`,
		locationID, from, from.AddDate(0, 0, sch.DaysAhead))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	booked := map[string]int{}
	for rows.Next() {
		var day time.Time
		var key string
		var n int
		if err := rows.Scan(&day, &key, &n); err != nil {
			return nil, err
		}
		booked[day.Format(time.DateOnly)+"|"+key] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return sch.Availability(now, booked), nil
}

func (s *Service) Slots(ctx context.Context, locationID uuid.UUID) ([]DayAvailability, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	var out []DayAvailability
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.SlotsIn(ctx, tx, locationID, time.Now())
		return err
	})
	return out, err
}

// BookSlot holds a delivery slot for ref (a checkout) until expires; the
// order confirms it (ConfirmSlot). Booking again with the same ref moves the
// hold. Capacity is never exceeded, also under concurrency: the capacity row
// is updated with a guard in one statement.
func (s *Service) BookSlot(ctx context.Context, tx db.TenantTx, locationID uuid.UUID, date, key, ref string, expires time.Time) error {
	day, err := time.Parse(time.DateOnly, date)
	if err != nil || ref == "" {
		return ErrSlotUnavailable
	}
	sch, enabled, err := s.schedule(ctx, tx, locationID)
	if err != nil {
		return err
	}
	sl, ok := sch.SlotFor(day, key)
	if !enabled || !ok || !sch.Bookable(storeNow(ctx, time.Now()), day, sl) {
		return ErrSlotUnavailable
	}
	if err := s.ReleaseSlot(ctx, tx, ref); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO delivery_slot_capacity (store_id, location_id, day, slot_key, capacity) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT DO NOTHING`, tx.StoreID(), locationID, day, key, sl.Capacity); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE delivery_slot_capacity SET capacity = greatest($4, booked), booked = booked + 1
		WHERE location_id = $1 AND day = $2 AND slot_key = $3 AND booked < $4`, locationID, day, key, sl.Capacity)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrSlotFull
	}
	_, err = tx.Exec(ctx, `INSERT INTO delivery_slot_holds (store_id, id, location_id, day, slot_key, ref, expires_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		tx.StoreID(), ids.New(), locationID, day, key, ref, expires)
	return err
}

// ConfirmSlot keeps a hold for good (the order was placed).
func (s *Service) ConfirmSlot(ctx context.Context, tx db.TenantTx, ref string) error {
	_, err := tx.Exec(ctx, `UPDATE delivery_slot_holds SET expires_at = NULL WHERE ref = $1`, ref)
	return err
}

// ReleaseSlot frees ref's slot (checkout abandoned, order cancelled).
func (s *Service) ReleaseSlot(ctx context.Context, tx db.TenantTx, ref string) error {
	var loc uuid.UUID
	var day time.Time
	var key string
	err := tx.QueryRow(ctx, `DELETE FROM delivery_slot_holds WHERE ref = $1 RETURNING location_id, day, slot_key`, ref).Scan(&loc, &day, &key)
	if noRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE delivery_slot_capacity SET booked = booked - 1 WHERE location_id = $1 AND day = $2 AND slot_key = $3 AND booked > 0`,
		loc, day, key)
	return err
}
