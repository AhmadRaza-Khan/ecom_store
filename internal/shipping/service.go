package shipping

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/inventory"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/money"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/store/storedb"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

var (
	ErrProfileNotFound = errs.NotFound("shipping_profile_not_found", "Shipping profile not found.")
	ErrPackageNotFound = errs.NotFound("package_not_found", "Package not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	ErrSlotFull        = errs.Conflict("delivery_slot_full", "This delivery slot is full. Choose another time.")
	ErrSlotUnavailable = errs.Invalid("delivery_slot_unavailable", "This delivery slot can't be booked.")
)

type Service struct {
	tdb       *db.TenantDB
	catalog   *catalog.Service
	inventory *inventory.Service
	log       *slog.Logger
}

func NewService(tdb *db.TenantDB, cat *catalog.Service, inv *inventory.Service, log *slog.Logger) *Service {
	return &Service{tdb: tdb, catalog: cat, inventory: inv, log: log}
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- money and weight ----------

func parseMoney(field, v, currency string) (int64, error) {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil || m.Amount < 0 {
		return 0, fieldErr(field, "invalid", "Enter an amount like 25.00.")
	}
	return m.Amount, nil
}

func parseOptMoney(field string, v *string, currency string) (*int64, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	n, err := parseMoney(field, *v, currency)
	return &n, err
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

func optDecimal(amount *int64, currency string) *string {
	if amount == nil {
		return nil
	}
	d := decimal(*amount, currency)
	return &d
}

// Weights in the API are kilograms ("1.5"); stored as grams.
func parseKg(field string, v *string) (*int64, error) {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(*v), 64)
	if err != nil || f < 0 || f > 1e6 {
		return nil, fieldErr(field, "invalid", "Enter a weight in kg, like 2.5.")
	}
	g := int64(f*1000 + 0.5)
	return &g, nil
}

func kg(grams *int64) *string {
	if grams == nil {
		return nil
	}
	s := strconv.FormatFloat(float64(*grams)/1000, 'f', -1, 64)
	return &s
}

// ---------- provisioning and setup guide ----------

// ProvisioningStep gives a new store its General profile: all its locations,
// a Domestic zone for its country, and no rates yet (the setup guide asks).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "shipping", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM shipping_profiles WHERE is_default)`).Scan(&exists); err != nil || exists {
				return err
			}
			p, g := ids.New(), ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO shipping_profiles (store_id, id, name, is_default) VALUES ($1, $2, 'General profile', true)`, st.ID, p); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO shipping_location_groups (store_id, id, profile_id, location_ids)
				VALUES ($1, $2, $3, coalesce((SELECT array_agg(id ORDER BY position) FROM locations WHERE is_active), '{}'))`, st.ID, g, p); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO shipping_zones (store_id, id, location_group_id, name, countries)
				VALUES ($1, $2, $3, 'Domestic', jsonb_build_array(jsonb_build_object('code', $4::text, 'provinces', '[]'::jsonb)))`,
				st.ID, ids.New(), g, strings.TrimSpace(st.Country))
			return err
		})
	}}
}

// HasDeliveryMethod reports whether customers can get anything: a shipping
// rate, local delivery or pickup (setup guide and launch check).
func (s *Service) HasDeliveryMethod(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM shipping_rates)
			OR EXISTS (SELECT 1 FROM local_delivery_settings d JOIN locations l ON l.store_id = d.store_id AND l.id = d.location_id
			           WHERE d.enabled AND l.is_active)
			OR EXISTS (SELECT 1 FROM locations WHERE pickup_enabled AND is_active)`).Scan(&ok)
	})
	return ok, err
}

func noRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }
