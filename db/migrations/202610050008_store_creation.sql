-- Store creation & provisioning (specs 06).

-- +goose Up
ALTER TABLE stores ADD COLUMN currency_locked_at timestamptz;
ALTER TABLE stores ADD COLUMN enabled_locales text[] NOT NULL DEFAULT '{en}';
ALTER TABLE stores ADD COLUMN weight_unit text NOT NULL DEFAULT 'kg' CHECK (weight_unit IN ('kg', 'g', 'lb', 'oz'));
ALTER TABLE stores ADD COLUMN unit_system text NOT NULL DEFAULT 'metric' CHECK (unit_system IN ('metric', 'imperial'));
ALTER TABLE stores ADD COLUMN launched_at timestamptz;

-- Merchant-editable store details (Settings > General). Tenant-owned.
CREATE TABLE store_settings (
  store_id            uuid PRIMARY KEY REFERENCES stores (id),
  legal_name          text NOT NULL DEFAULT '',
  tax_registration_no text NOT NULL DEFAULT '',
  address             jsonb NOT NULL DEFAULT '{}',
  contact_email       citext,
  sender_email_name   text NOT NULL DEFAULT '',
  support_phone       text NOT NULL DEFAULT '',
  order_prefix        text NOT NULL DEFAULT '#',
  order_suffix        text NOT NULL DEFAULT '',
  next_order_number   bigint NOT NULL DEFAULT 1001,
  industry            text NOT NULL DEFAULT '',
  sells               text[] NOT NULL DEFAULT '{}',
  brand               jsonb NOT NULL DEFAULT '{}',   -- primary colour, logo asset id
  password_protected  boolean NOT NULL DEFAULT true, -- until launch
  storefront_password_hash text,
  customer_accounts   text NOT NULL DEFAULT 'optional' CHECK (customer_accounts IN ('disabled', 'optional', 'required')),
  setup_guide_dismissed boolean NOT NULL DEFAULT false,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  version             integer NOT NULL DEFAULT 1
);
CREATE TRIGGER store_settings_set_updated_at BEFORE UPDATE ON store_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Per-step progress of the store.provision job (resumable, idempotent).
CREATE TABLE store_provisioning (
  store_id    uuid PRIMARY KEY REFERENCES stores (id),
  steps       jsonb NOT NULL DEFAULT '{}', -- {"step": {"done_at": "...", "error": "..."}}
  params      jsonb NOT NULL DEFAULT '{}', -- wizard input (theme, colour, logo, demo data)
  started_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  failures    integer NOT NULL DEFAULT 0
);

ALTER TABLE store_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE store_provisioning ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_provisioning FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_provisioning
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- The store context lookups gain the fields admin pages need everywhere.
DROP FUNCTION store_context_by_id(uuid);
DROP FUNCTION store_context_by_host(text);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development
    FROM domains_index d JOIN stores s ON s.id = d.store_id WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;

-- +goose Down
DROP FUNCTION store_context_by_host(text);
DROP FUNCTION store_context_by_id(uuid);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale
    FROM domains_index d JOIN stores s ON s.id = d.store_id WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;
DROP TABLE store_provisioning;
DROP TABLE store_settings;
ALTER TABLE stores DROP COLUMN launched_at, DROP COLUMN unit_system, DROP COLUMN weight_unit,
  DROP COLUMN enabled_locales, DROP COLUMN currency_locked_at;
