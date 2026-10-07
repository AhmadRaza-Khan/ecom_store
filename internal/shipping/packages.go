package shipping

import (
	"context"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

// Package is a saved box size (labels, module 14 couriers; packing).
type Package struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Type    string    `json:"type"` // box | envelope | soft_package
	Length  float64   `json:"length"`
	Width   float64   `json:"width"`
	Height  float64   `json:"height"`
	Unit    string    `json:"unit"`   // cm | in
	Weight  string    `json:"weight"` // empty package, kg
	Default bool      `json:"is_default"`
}

type PackageInput struct {
	Name    string  `json:"name"`
	Type    string  `json:"type"`
	Length  float64 `json:"length"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
	Unit    string  `json:"unit"`
	Weight  string  `json:"weight"`
	Default bool    `json:"is_default"`
}

func (in *PackageInput) validate() (int64, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Type == "" {
		in.Type = "box"
	}
	if in.Unit == "" {
		in.Unit = "cm"
	}
	switch {
	case in.Name == "" || len([]rune(in.Name)) > 255:
		return 0, fieldErr("name", "required", "Enter a package name.")
	case in.Type != "box" && in.Type != "envelope" && in.Type != "soft_package":
		return 0, fieldErr("type", "invalid", "Choose box, envelope or soft package.")
	case in.Unit != "cm" && in.Unit != "in":
		return 0, fieldErr("unit", "invalid", "Use cm or in.")
	case in.Length <= 0 || in.Length > 10000 || in.Width <= 0 || in.Width > 10000:
		return 0, fieldErr("length", "invalid", "Enter the package dimensions.")
	case in.Height < 0 || in.Height > 10000 || in.Type == "box" && in.Height == 0:
		return 0, fieldErr("height", "invalid", "Enter the package height.")
	}
	w, err := parseKg("weight", &in.Weight)
	if err != nil {
		return 0, err
	}
	if w == nil {
		return 0, nil
	}
	return *w, nil
}

const packageCols = `id, name, type, length::float8, width::float8, height::float8, unit, weight_grams, is_default`

func scanPackage(r pgx.CollectableRow) (Package, error) {
	var p Package
	var g int64
	err := r.Scan(&p.ID, &p.Name, &p.Type, &p.Length, &p.Width, &p.Height, &p.Unit, &g, &p.Default)
	p.Weight = strconv.FormatFloat(float64(g)/1000, 'f', -1, 64)
	return p, err
}

func (s *Service) Packages(ctx context.Context) ([]Package, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return nil, err
	}
	out := []Package{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+packageCols+` FROM shipping_packages ORDER BY is_default DESC, created_at, id`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scanPackage)
		if out == nil {
			out = []Package{}
		}
		return err
	})
	return out, err
}

// SavePackage creates (id nil) or updates a package. The first package is
// the default; making one default unsets the others.
func (s *Service) SavePackage(ctx context.Context, id *uuid.UUID, in PackageInput) (Package, error) {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return Package{}, err
	}
	grams, err := in.validate()
	if err != nil {
		return Package{}, err
	}
	var out Package
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM shipping_packages`).Scan(&n); err != nil {
			return err
		}
		if id == nil && n >= 100 {
			return errs.Invalid("too_many_packages", "A store can save at most 100 packages.")
		}
		def := in.Default || n == 0
		if def {
			if _, err := tx.Exec(ctx, `UPDATE shipping_packages SET is_default = false WHERE is_default`); err != nil {
				return err
			}
		}
		var rows pgx.Rows
		action := "shipping_package.updated"
		if id == nil {
			action = "shipping_package.created"
			rows, err = tx.Query(ctx, `INSERT INTO shipping_packages (store_id, id, name, type, length, width, height, unit, weight_grams, is_default)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING `+packageCols,
				tx.StoreID(), ids.New(), in.Name, in.Type, in.Length, in.Width, in.Height, in.Unit, grams, def)
		} else {
			rows, err = tx.Query(ctx, `UPDATE shipping_packages SET name = $2, type = $3, length = $4, width = $5, height = $6, unit = $7,
				weight_grams = $8, is_default = $9 OR is_default WHERE id = $1 RETURNING `+packageCols,
				*id, in.Name, in.Type, in.Length, in.Width, in.Height, in.Unit, grams, def)
		}
		if err != nil {
			return err
		}
		if out, err = pgx.CollectExactlyOneRow(rows, scanPackage); noRows(err) {
			return ErrPackageNotFound
		} else if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "shipping_package", ResourceID: out.ID.String(),
			Metadata: map[string]any{"name": out.Name}})
	})
	return out, err
}

func (s *Service) DeletePackage(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.SettingsShipping); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var name string
		var def bool
		err := tx.QueryRow(ctx, `DELETE FROM shipping_packages WHERE id = $1 RETURNING name, is_default`, id).Scan(&name, &def)
		if noRows(err) {
			return ErrPackageNotFound
		}
		if err != nil {
			return err
		}
		if def { // another package becomes the default
			if _, err := tx.Exec(ctx, `UPDATE shipping_packages SET is_default = true
				WHERE id = (SELECT id FROM shipping_packages ORDER BY created_at, id LIMIT 1)`); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "shipping_package.deleted", ResourceType: "shipping_package", ResourceID: id.String(),
			Metadata: map[string]any{"name": name}})
	})
}
