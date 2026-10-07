package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
)

// Locations as shipping (module 14) sees them: where they are, and their
// pickup settings. Shipping owns delivery; locations stay owned here.

// LocationsIn lists all locations inside tx, in display order.
func (s *Service) LocationsIn(ctx context.Context, tx db.TenantTx) ([]Location, error) {
	ls, err := inventorydb.New(tx).ListLocations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Location, len(ls))
	for i, l := range ls {
		out[i] = locationView(l)
	}
	return out, nil
}

type PickupInput struct {
	Enabled      bool   `json:"enabled"`
	ReadyTime    string `json:"ready_time"`
	Instructions string `json:"instructions"`
}

// SetPickup changes a location's "Pickup in store" settings.
func (s *Service) SetPickup(ctx context.Context, id uuid.UUID, in PickupInput) (Location, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return Location{}, err
	}
	if !readyTimes[in.ReadyTime] {
		return Location{}, fieldErr("ready_time", "invalid", "Choose when orders are usually ready.")
	}
	in.Instructions = strings.TrimSpace(in.Instructions)
	if len([]rune(in.Instructions)) > 1000 {
		return Location{}, fieldErr("instructions", "too_long", "Keep instructions under 1,000 characters.")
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
		if in.Enabled && !cur.IsActive {
			return errs.Conflict("location_inactive", "Activate this location before offering pickup there.")
		}
		if _, err := tx.Exec(ctx, `UPDATE locations SET pickup_enabled = $2, pickup_ready_time = $3, pickup_instructions = $4, version = version + 1
			WHERE id = $1`, id, in.Enabled, in.ReadyTime, in.Instructions); err != nil {
			return err
		}
		l, err := q.GetLocation(ctx, id)
		if err != nil {
			return err
		}
		out = locationView(l)
		return audit.Write(ctx, tx, audit.Entry{Action: "location.pickup_updated", ResourceType: "location", ResourceID: id.String(),
			Changes: audit.Diff(locationView(cur), out)})
	})
	return out, err
}

// SetCoordinates pins a location on the map (local delivery radius and
// distance to customers).
func (s *Service) SetCoordinates(ctx context.Context, tx db.TenantTx, id uuid.UUID, lat, lng *float64) error {
	if (lat == nil) != (lng == nil) || lat != nil && (*lat < -90 || *lat > 90 || *lng < -180 || *lng > 180) {
		return fieldErr("location.latitude", "invalid", "Pin the location on the map.")
	}
	q := inventorydb.New(tx)
	cur, err := q.GetLocation(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLocationNotFound
	}
	if err != nil {
		return err
	}
	v := locationView(cur)
	if (v.Address.Latitude == nil && lat == nil) || (v.Address.Latitude != nil && lat != nil && *v.Address.Latitude == *lat && *v.Address.Longitude == *lng) {
		return nil
	}
	v.Address.Latitude, v.Address.Longitude = lat, lng
	addr, _ := json.Marshal(v.Address)
	if _, err := tx.Exec(ctx, `UPDATE locations SET address = $2, version = version + 1 WHERE id = $1`, id, addr); err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: "location.pinned", ResourceType: "location", ResourceID: id.String(),
		Metadata: map[string]any{"latitude": lat, "longitude": lng}})
}
