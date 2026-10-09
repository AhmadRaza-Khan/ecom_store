-- Tax engine (specs 15 §1, calculation part). Invoices and e-invoicing come
-- with phase 4. Default rates are global data with effective dates, so a
-- country introducing or changing VAT is a row, not a release.

-- +goose Up

-- ---------- global default rates (read-only for stores) ----------
CREATE TABLE tax_rates (
  id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  country        char(2) NOT NULL CHECK (country ~ '^[A-Z]{2}$'),
  region         text NOT NULL DEFAULT '',  -- '' = the whole country
  rate           numeric(6, 4) NOT NULL CHECK (rate >= 0 AND rate < 1),
  name           text NOT NULL,             -- "VAT"
  name_ar        text NOT NULL DEFAULT '',
  effective_from date NOT NULL,
  effective_to   date,                       -- exclusive; NULL = still in force
  CHECK (effective_to IS NULL OR effective_to > effective_from)
);
CREATE INDEX tax_rates_lookup_idx ON tax_rates (country, region, effective_from DESC);
GRANT SELECT ON tax_rates TO sooquna_app, sooquna_readonly;
REVOKE INSERT, UPDATE, DELETE ON tax_rates FROM sooquna_app;

-- Defaults the merchant confirms (specs 15: verify with a GCC tax advisor).
INSERT INTO tax_rates (country, rate, name, name_ar, effective_from) VALUES
  ('AE', 0.0500, 'VAT', 'ضريبة القيمة المضافة', '2018-01-01'),
  ('SA', 0.0500, 'VAT', 'ضريبة القيمة المضافة', '2018-01-01'),
  ('BH', 0.0500, 'VAT', 'ضريبة القيمة المضافة', '2019-01-01'),
  ('OM', 0.0500, 'VAT', 'ضريبة القيمة المضافة', '2021-04-16'),
  ('QA', 0.0000, 'VAT', 'ضريبة القيمة المضافة', '2000-01-01'),
  ('KW', 0.0000, 'VAT', 'ضريبة القيمة المضافة', '2000-01-01');
-- Rate changes since introduction: KSA 15% from 2020-07-01, Bahrain 10% from 2022-01-01.
UPDATE tax_rates SET effective_to = '2020-07-01' WHERE country = 'SA';
UPDATE tax_rates SET effective_to = '2022-01-01' WHERE country = 'BH';
INSERT INTO tax_rates (country, rate, name, name_ar, effective_from) VALUES
  ('SA', 0.1500, 'VAT', 'ضريبة القيمة المضافة', '2020-07-01'),
  ('BH', 0.1000, 'VAT', 'ضريبة القيمة المضافة', '2022-01-01');

-- ---------- per store ----------
CREATE TABLE tax_settings (
  store_id               uuid PRIMARY KEY REFERENCES stores (id),
  prices_include_tax     boolean NOT NULL DEFAULT true,  -- GCC norm
  charge_tax_on_shipping boolean NOT NULL DEFAULT true,
  rounding               text NOT NULL DEFAULT 'per_line' CHECK (rounding IN ('per_line', 'per_invoice')),
  display_mode           text NOT NULL DEFAULT 'inclusive' CHECK (display_mode IN ('inclusive', 'exclusive')),
  updated_at             timestamptz NOT NULL DEFAULT now(),
  version                integer NOT NULL DEFAULT 1
);
CREATE TRIGGER tax_settings_set_updated_at BEFORE UPDATE ON tax_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Where the store collects tax: one row per country (an active registration
-- means "collect here").
CREATE TABLE tax_registrations (
  store_id             uuid NOT NULL REFERENCES stores (id),
  id                   uuid NOT NULL,
  country              char(2) NOT NULL CHECK (country ~ '^[A-Z]{2}$'),
  number               text NOT NULL DEFAULT '' CHECK (length(number) <= 64), -- VAT / TRN
  name_on_registration text NOT NULL DEFAULT '' CHECK (length(name_on_registration) <= 255),
  effective_from       date NOT NULL DEFAULT CURRENT_DATE,
  active               boolean NOT NULL DEFAULT true,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, country)
);
CREATE TRIGGER tax_registrations_set_updated_at BEFORE UPDATE ON tax_registrations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Overrides: a different rate for a country (custom default), a product, the
-- products in a collection, or shipping.
CREATE TABLE store_tax_overrides (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  scope      text NOT NULL CHECK (scope IN ('country', 'product', 'collection', 'shipping')),
  scope_id   uuid,                                  -- product / collection id
  country    char(2) NOT NULL CHECK (country ~ '^[A-Z]{2}$'),
  region     text NOT NULL DEFAULT '',
  rate       numeric(6, 4) NOT NULL CHECK (rate >= 0 AND rate < 1),
  name       text NOT NULL DEFAULT '' CHECK (length(name) <= 100),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  CHECK ((scope IN ('product', 'collection')) = (scope_id IS NOT NULL))
);
CREATE UNIQUE INDEX store_tax_overrides_key ON store_tax_overrides (store_id, scope, coalesce(scope_id, '00000000-0000-0000-0000-000000000000'), country, region);
CREATE TRIGGER store_tax_overrides_set_updated_at BEFORE UPDATE ON store_tax_overrides FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['tax_settings', 'tax_registrations', 'store_tax_overrides']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- ---------- backfill existing stores ----------
INSERT INTO tax_settings (store_id) SELECT id FROM stores ON CONFLICT DO NOTHING;
-- Collect in the home country when it has VAT (the merchant adds the number).
INSERT INTO tax_registrations (store_id, id, country, effective_from)
SELECT s.id, gen_random_uuid(), s.country, CURRENT_DATE FROM stores s
WHERE EXISTS (SELECT 1 FROM tax_rates r WHERE r.country = s.country AND r.rate > 0 AND r.effective_to IS NULL)
ON CONFLICT DO NOTHING;

-- +goose Down
DROP TABLE store_tax_overrides;
DROP TABLE tax_registrations;
DROP TABLE tax_settings;
DROP TABLE tax_rates;
