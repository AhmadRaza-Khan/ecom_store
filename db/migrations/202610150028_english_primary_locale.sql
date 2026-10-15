-- English is the primary storefront language whenever a store has it
-- enabled; Arabic is served under /ar/ when the shopper chooses it.
-- Stores created with the old Arabic-first default are moved over.

-- +goose Up
UPDATE stores
SET primary_locale = 'en',
    enabled_locales = ARRAY['en'] || array_remove(enabled_locales, 'en')
WHERE 'en' = ANY (enabled_locales) AND primary_locale <> 'en';

-- +goose Down
-- Which stores were Arabic-first isn't recorded; nothing to undo.
SELECT 1;
