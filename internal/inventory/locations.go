package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/store/storedb"
)

var ErrLocationNotFound = errs.NotFound("location_not_found", "Location not found.")

type Address struct {
	Address1   string `json:"address1"`
	Address2   string `json:"address2"`
	City       string `json:"city"`
	Region     string `json:"region"`
	PostalCode string `json:"postal_code"`
	Country    string `json:"country"`
}

type LocationInput struct {
	Name                string  `json:"name"`
	Address             Address `json:"address"`
	Phone               string  `json:"phone"`
	FulfilsOnlineOrders bool    `json:"fulfils_online_orders"`
	PickupEnabled       bool    `json:"pickup_enabled"`
	PickupInstructions  string  `json:"pickup_instructions"`
	PickupReadyTime     string  `json:"pickup_ready_time"`
	Version             int32   `json:"version"`
}

type Location struct {
	ID                  uuid.UUID `json:"id"`
	Name                string    `json:"name"`
	Address             Address   `json:"address"`
	Phone               string    `json:"phone"`
	FulfilsOnlineOrders bool      `json:"fulfils_online_orders"`
	PickupEnabled       bool      `json:"pickup_enabled"`
	PickupInstructions  string    `json:"pickup_instructions"`
	PickupReadyTime     string    `json:"pickup_ready_time"`
	Active              bool      `json:"is_active"`
	Position            int32     `json:"position"`
	UpdatedAt           time.Time `json:"updated_at"`
	Version             int32     `json:"version"`
}

func locationView(l inventorydb.Location) Location {
	out := Location{ID: l.ID, Name: l.Name, Phone: l.Phone, FulfilsOnlineOrders: l.FulfilsOnlineOrders, PickupEnabled: l.PickupEnabled,
		PickupInstructions: l.PickupInstructions, PickupReadyTime: l.PickupReadyTime, Active: l.IsActive, Position: l.Position,
		UpdatedAt: l.UpdatedAt, Version: l.Version}
	_ = json.Unmarshal(l.Address, &out.Address)
	return out
}

var readyTimes = map[string]bool{"1h": true, "2h": true, "4h": true, "24h": true, "2d": true, "5d": true}

func (in *LocationInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 255 {
		return fieldErr("name", "required", "Enter a location name.")
	}
	in.Address.Country = strings.ToUpper(strings.TrimSpace(in.Address.Country))
	if in.Address.Country != "" && len(in.Address.Country) != 2 {
		return fieldErr("address.country", "invalid", "Use a 2-letter country code.")
	}
	if in.PickupReadyTime == "" {
		in.PickupReadyTime = "1h"
	}
	if !readyTimes[in.PickupReadyTime] {
		return fieldErr("pickup_ready_time", "invalid", "Choose a pickup preparation time.")
	}
	return nil
}

func (s *Service) Locations(ctx context.Context) ([]Location, error) {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		if err2 := authz.Require(ctx, authz.SettingsGeneral); err2 != nil {
			return nil, err
		}
	}
	out := []Location{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		rows, err := q.ListLocations(ctx)
		for _, l := range rows {
			if allowedLocation(ctx, l.ID) {
				out = append(out, locationView(l))
			}
		}
		return err
	})
	return out, err
}

func (s *Service) Location(ctx context.Context, id uuid.UUID) (Location, error) {
	if err := requireLocation(ctx, id); err != nil {
		return Location{}, ErrLocationNotFound
	}
	var out Location
	err := s.inStore(ctx, func(_ db.TenantTx, q *inventorydb.Queries) error {
		l, err := q.GetLocation(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLocationNotFound
		}
		out = locationView(l)
		return err
	})
	return out, err
}

// CreateLocation adds a location (within the plan's location limit) and a
// zero level for every inventory item.
func (s *Service) CreateLocation(ctx context.Context, in LocationInput) (Location, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Location{}, err
	}
	if err := in.validate(); err != nil {
		return Location{}, err
	}
	var out Location
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		if s.billing != nil {
			limit, err := s.billing.Limit(ctx, tx.StoreID(), "locations")
			if err != nil {
				return err
			}
			n, err := q.CountActiveLocations(ctx)
			if err != nil {
				return err
			}
			if limit > 0 && n >= limit {
				return errs.Forbidden("plan_limit_locations", fmt.Sprintf("Your plan includes %d location(s). Upgrade to add more.", limit))
			}
		}
		addr, _ := json.Marshal(in.Address)
		l, err := q.InsertLocation(ctx, inventorydb.InsertLocationParams{StoreID: tx.StoreID(), ID: ids.New(), Name: in.Name, Address: addr,
			Phone: strings.TrimSpace(in.Phone), FulfilsOnlineOrders: in.FulfilsOnlineOrders, PickupEnabled: in.PickupEnabled,
			PickupInstructions: strings.TrimSpace(in.PickupInstructions), PickupReadyTime: in.PickupReadyTime})
		if isUnique(err) {
			return fieldErr("name", "taken", "Another location has this name.")
		}
		if err != nil {
			return err
		}
		if err := q.EnsureLevelsForLocation(ctx, inventorydb.EnsureLevelsForLocationParams{StoreID: tx.StoreID(), LocationID: l.ID}); err != nil {
			return err
		}
		out = locationView(l)
		return audit.Write(ctx, tx, audit.Entry{Action: "location.created", ResourceType: "location", ResourceID: l.ID.String(),
			Metadata: map[string]any{"name": l.Name}})
	})
	return out, err
}

func isUnique(err error) bool {
	var pg interface{ SQLState() string }
	return errors.As(err, &pg) && pg.SQLState() == "23505"
}

func (s *Service) UpdateLocation(ctx context.Context, id uuid.UUID, in LocationInput) (Location, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Location{}, err
	}
	if err := in.validate(); err != nil {
		return Location{}, err
	}
	var out Location
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetLocation(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLocationNotFound
		}
		if err != nil {
			return err
		}
		addr, _ := json.Marshal(in.Address)
		l, err := q.UpdateLocation(ctx, inventorydb.UpdateLocationParams{ID: id, Name: in.Name, Address: addr, Phone: strings.TrimSpace(in.Phone),
			FulfilsOnlineOrders: in.FulfilsOnlineOrders, PickupEnabled: in.PickupEnabled, PickupInstructions: strings.TrimSpace(in.PickupInstructions),
			PickupReadyTime: in.PickupReadyTime, Version: in.Version})
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This location was changed by someone else.")
		}
		if isUnique(err) {
			return fieldErr("name", "taken", "Another location has this name.")
		}
		if err != nil {
			return err
		}
		out = locationView(l)
		return audit.Write(ctx, tx, audit.Entry{Action: "location.updated", ResourceType: "location", ResourceID: id.String(),
			Changes: audit.Diff(locationView(cur), out)})
	})
	return out, err
}

// SetLocationActive deactivates (stock stays, nothing is sold from it) or
// reactivates a location. The last active location can't be deactivated, nor
// one holding committed, reserved or incoming units (open orders/transfers).
func (s *Service) SetLocationActive(ctx context.Context, id uuid.UUID, active bool) (Location, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Location{}, err
	}
	var out Location
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetLocation(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLocationNotFound
		}
		if err != nil {
			return err
		}
		if !active && cur.IsActive {
			n, err := q.CountActiveLocations(ctx)
			if err != nil {
				return err
			}
			if n <= 1 {
				return errs.Invalid("last_location", "A store needs at least one active location.")
			}
			var pending int
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(committed + reserved + incoming), 0) FROM inventory_levels WHERE location_id = $1`, id).Scan(&pending); err != nil {
				return err
			}
			if pending > 0 {
				return errs.Invalid("location_busy", "This location has unfulfilled orders, reservations or incoming stock. Move them first.")
			}
		}
		if active && !cur.IsActive && s.billing != nil {
			limit, err := s.billing.Limit(ctx, tx.StoreID(), "locations")
			if err != nil {
				return err
			}
			n, err := q.CountActiveLocations(ctx)
			if err != nil {
				return err
			}
			if limit > 0 && n >= limit {
				return errs.Forbidden("plan_limit_locations", fmt.Sprintf("Your plan includes %d location(s). Upgrade to add more.", limit))
			}
		}
		l, err := q.SetLocationActive(ctx, inventorydb.SetLocationActiveParams{ID: id, IsActive: active})
		if err != nil {
			return err
		}
		if active {
			if err := q.EnsureLevelsForLocation(ctx, inventorydb.EnsureLevelsForLocationParams{StoreID: tx.StoreID(), LocationID: id}); err != nil {
				return err
			}
		}
		out = locationView(l)
		action := "location.deactivated"
		if active {
			action = "location.activated"
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "location", ResourceID: id.String(), Metadata: map[string]any{"name": l.Name}})
	})
	return out, err
}

// DeleteLocation removes a location that never held stock and isn't
// referenced by purchase orders, transfers or counts (otherwise deactivate).
func (s *Service) DeleteLocation(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		cur, err := q.GetLocation(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLocationNotFound
		}
		if err != nil {
			return err
		}
		stock, err := q.LocationStock(ctx, id)
		if err != nil {
			return err
		}
		if stock > 0 {
			return errs.Invalid("location_has_stock", "This location has inventory. Move it elsewhere or deactivate the location instead.")
		}
		if cur.IsActive {
			n, err := q.CountActiveLocations(ctx)
			if err != nil {
				return err
			}
			if n <= 1 {
				return errs.Invalid("last_location", "A store needs at least one active location.")
			}
		}
		if err := q.DeleteLevelsAt(ctx, id); err != nil {
			return err
		}
		if _, err := q.DeleteLocation(ctx, id); err != nil {
			var pg interface{ SQLState() string }
			if errors.As(err, &pg) && pg.SQLState() == "23503" {
				return errs.Invalid("location_in_use", "Purchase orders, transfers or counts use this location. Deactivate it instead.")
			}
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "location.deleted", ResourceType: "location", ResourceID: id.String(), Metadata: map[string]any{"name": cur.Name}})
	})
}

// ProvisioningStep gives new stores their first location and settings (06).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "inventory", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			q := inventorydb.New(tx)
			if _, err := q.GetSettings(ctx, st.ID); err != nil {
				return err
			}
			n, err := q.CountActiveLocations(ctx)
			if err != nil || n > 0 {
				return err
			}
			addr, _ := json.Marshal(Address{Country: st.Country})
			_, err = q.InsertLocation(ctx, inventorydb.InsertLocationParams{StoreID: st.ID, ID: ids.New(), Name: "Main location", Address: addr,
				FulfilsOnlineOrders: true, PickupReadyTime: "1h"})
			return err
		})
	}}
}
