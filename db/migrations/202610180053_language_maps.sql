-- Names in any language (adding a language is files only, docs/I18N.md):
-- taxonomy categories and platform tax rates keep their translations in a
-- {"<language>": "<text>"} map instead of one column per language. The
-- taxonomy's translations come from phrasebooks (internal/catalog/taxonomy/
-- names/<code>.json), applied by `migrate up` whenever they change.

-- +goose Up
ALTER TABLE taxonomy_categories ADD COLUMN names jsonb NOT NULL DEFAULT '{}';
ALTER TABLE taxonomy_categories ADD COLUMN full_names jsonb NOT NULL DEFAULT '{}';
UPDATE taxonomy_categories SET
  names = CASE WHEN name_ar <> '' THEN jsonb_build_object('ar', name_ar) ELSE '{}' END,
  full_names = CASE WHEN full_name_ar <> '' THEN jsonb_build_object('ar', full_name_ar) ELSE '{}' END;
DROP INDEX IF EXISTS taxonomy_search_ar_idx;
ALTER TABLE taxonomy_categories DROP COLUMN name_ar;
ALTER TABLE taxonomy_categories DROP COLUMN full_name_ar;
-- Search in every language's path at once.
CREATE INDEX taxonomy_search_names_idx ON taxonomy_categories USING gin ((full_names::text) gin_trgm_ops);

ALTER TABLE tax_rates ADD COLUMN names jsonb NOT NULL DEFAULT '{}';
UPDATE tax_rates SET names = CASE WHEN name_ar <> '' THEN jsonb_build_object('ar', name_ar) ELSE '{}' END;
ALTER TABLE tax_rates DROP COLUMN name_ar;

-- +goose Down
ALTER TABLE tax_rates ADD COLUMN name_ar text NOT NULL DEFAULT '';
UPDATE tax_rates SET name_ar = coalesce(names->>'ar', '');
ALTER TABLE tax_rates DROP COLUMN names;
DROP INDEX IF EXISTS taxonomy_search_names_idx;
ALTER TABLE taxonomy_categories ADD COLUMN name_ar text NOT NULL DEFAULT '';
ALTER TABLE taxonomy_categories ADD COLUMN full_name_ar text NOT NULL DEFAULT '';
UPDATE taxonomy_categories SET name_ar = coalesce(names->>'ar', ''), full_name_ar = coalesce(full_names->>'ar', '');
CREATE INDEX taxonomy_search_ar_idx ON taxonomy_categories USING gin (full_name_ar gin_trgm_ops);
ALTER TABLE taxonomy_categories DROP COLUMN full_names;
ALTER TABLE taxonomy_categories DROP COLUMN names;
