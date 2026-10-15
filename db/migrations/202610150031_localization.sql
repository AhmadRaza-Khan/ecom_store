-- Languages and translations (specs 28 §1, §2, §4, §6): the store's
-- storefront languages, translated content, and how prices, digits and
-- dates are shown per language.

-- +goose Up
-- A store's storefront languages. The primary one is stores.primary_locale;
-- stores.enabled_locales mirrors the published ones (the tenancy context).
CREATE TABLE store_locales (
  store_id   uuid NOT NULL REFERENCES stores (id),
  locale     text NOT NULL CHECK (locale ~ '^[a-z]{2}(-[A-Z]{2})?$'),
  published  boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, locale)
);
INSERT INTO store_locales (store_id, locale, published)
SELECT id, unnest(enabled_locales), true FROM stores ON CONFLICT DO NOTHING;
INSERT INTO store_locales (store_id, locale, published)
SELECT id, primary_locale, true FROM stores ON CONFLICT DO NOTHING;

-- One translated field of one resource. digest is the hash of the source
-- text when it was translated: a different source digest means outdated.
CREATE TABLE translations (
  store_id      uuid NOT NULL REFERENCES stores (id),
  resource_type text NOT NULL CHECK (resource_type ~ '^[a-z_]{2,40}$'),
  resource_id   text NOT NULL CHECK (length(resource_id) BETWEEN 1 AND 200),
  locale        text NOT NULL CHECK (locale ~ '^[a-z]{2}(-[A-Z]{2})?$'),
  key           text NOT NULL CHECK (length(key) BETWEEN 1 AND 500),
  value         text NOT NULL,
  digest        text NOT NULL,
  updated_by    text NOT NULL DEFAULT '',
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, resource_type, resource_id, locale, key)
);
CREATE INDEX translations_locale_idx ON translations (store_id, locale, resource_type);
-- Translated handles (/ar/products/عباية-سوداء) resolve back to the resource.
CREATE INDEX translations_handle_idx ON translations (store_id, resource_type, locale, value) WHERE key = 'handle';

-- {arabic_digits, hijri_dates, translate_handles, money_formats: {locale: {money, money_with_currency}}}
ALTER TABLE store_settings ADD COLUMN localization jsonb NOT NULL DEFAULT '{}';

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['store_locales', 'translations']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE store_settings DROP COLUMN localization;
DROP TABLE translations;
DROP TABLE store_locales;
