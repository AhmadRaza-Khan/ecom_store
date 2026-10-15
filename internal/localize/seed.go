package localize

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Default translations (specs 28 §8: no untranslated text in an Arabic
// buyer journey). What the platform and its themes write for a new store —
// policies, default menus, a theme's sample content — comes with
// translations, added when the store has the language. Only text still as
// shipped is translated; nothing the merchant wrote is touched, and an
// existing translation is never replaced.

// Seeder adds default translations for one language.
type Seeder func(ctx context.Context, tx db.TenantTx, locale, storeName string) error

// RegisterSeeder adds a module's default translations.
func (s *Service) RegisterSeeder(fn Seeder) { s.seeders = append(s.seeders, fn) }

func (s *Service) seed(ctx context.Context, tx db.TenantTx, locale, storeName string) error {
	for _, fn := range append([]Seeder{s.seedTheme}, s.seeders...) {
		if err := fn(ctx, tx, locale, storeName); err != nil {
			return err
		}
	}
	return nil
}

// SeedDefaults adds a language's default translations to a store (also
// `sooqunactl localize seed` for stores that had the language before).
func (s *Service) SeedDefaults(ctx context.Context, tx db.TenantTx, locale, storeName string) error {
	return s.seed(ctx, tx, locale, storeName)
}

// Seed stores one default translation unless one exists.
func Seed(ctx context.Context, tx db.TenantTx, typ, id, locale, key, value, source string) error {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO translations (store_id, resource_type, resource_id, locale, key, value, digest, updated_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'Sooquna') ON CONFLICT DO NOTHING`, tx.StoreID(), typ, id, locale, key, value, Digest(source))
	return err
}

// seedTheme: the live theme's locales/<lang>.content.json — {key: [shipped
// source, translation]} for its sample text.
func (s *Service) seedTheme(ctx context.Context, tx db.TenantTx, locale, _ string) error {
	var themeID string
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT id::text FROM themes WHERE role = 'main'), '')`).Scan(&themeID); err != nil || themeID == "" {
		return err
	}
	files, err := themeFiles(ctx, tx, themeID, func(p string) bool { return p == "locales/"+locale+".content.json" })
	if err != nil || files["locales/"+locale+".content.json"] == nil {
		return err
	}
	var shipped map[string][2]string
	if err := json.Unmarshal(files["locales/"+locale+".content.json"], &shipped); err != nil {
		return nil //nolint:nilerr // a malformed sample file only skips the sample text
	}
	fields, err := themeContent(ctx, tx, themeID)
	if err != nil {
		return err
	}
	for _, f := range fields {
		if pair, ok := shipped[f.Key]; ok && pair[0] == f.Source {
			if err := Seed(ctx, tx, "theme", themeID, locale, f.Key, pair[1], f.Source); err != nil {
				return err
			}
		}
	}
	return nil
}
