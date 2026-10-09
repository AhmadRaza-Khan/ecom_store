-- Multitenancy (specs 02): global store registry, host index, and the first
-- tenant-owned table (idempotency_keys) with the standard RLS pattern.
--
-- Global tables are not readable by sooquna_app directly. The app resolves stores via
-- the narrow SECURITY DEFINER lookup functions below; everything else goes through
-- the sooquna_platform pool.

-- +goose Up
CREATE TABLE store_cells (
  id          text PRIMARY KEY,
  description text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now()
);
INSERT INTO store_cells (id, description) VALUES ('c1', 'Primary cell');

CREATE TYPE store_status AS ENUM ('provisioning', 'trial', 'active', 'paused', 'frozen', 'closed');

-- Organisation, plan and wizard columns are added by modules 05/06/29.
CREATE TABLE stores (
  id             uuid PRIMARY KEY,
  cell_id        text NOT NULL DEFAULT 'c1' REFERENCES store_cells (id),
  handle         citext NOT NULL UNIQUE
                 CHECK (handle ~ '^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$'),
  name           text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  status         store_status NOT NULL DEFAULT 'provisioning',
  country        char(2) NOT NULL,
  currency       char(3) NOT NULL,
  timezone       text NOT NULL DEFAULT 'UTC',
  primary_locale text NOT NULL DEFAULT 'en',
  closed_at      timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1
);
CREATE TRIGGER stores_set_updated_at BEFORE UPDATE ON stores
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- hostname -> store, for the storefront resolver. Holds the default
-- {handle}.sooquna.store host and verified custom domains (module 22). Hostnames
-- are stored normalised: lowercase ASCII (punycode), no port, no trailing dot.
CREATE TABLE domains_index (
  hostname   text PRIMARY KEY CHECK (hostname = lower(hostname) AND hostname !~ '[:/]' AND hostname !~ '\.$'),
  store_id   uuid NOT NULL REFERENCES stores (id),
  is_primary boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX domains_index_store_id_idx ON domains_index (store_id);
CREATE UNIQUE INDEX domains_index_one_primary_idx ON domains_index (store_id) WHERE is_primary;
CREATE TRIGGER domains_index_set_updated_at BEFORE UPDATE ON domains_index
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

REVOKE ALL ON store_cells, stores, domains_index FROM sooquna_app, sooquna_readonly;

-- Narrow lookups for the app role. They return only what request routing needs.
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale
    FROM stores s
   WHERE s.id = p_store_id;
$$;

CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale
    FROM domains_index d
    JOIN stores s ON s.id = d.store_id
   WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;

-- Idempotency-Key storage (00_architecture §7). Tenant-owned: standard RLS pattern.
-- NULLIF: once a pooled session has used app.store_id, current_setting() returns ''
-- (not NULL) outside WithStore; ''::uuid would raise instead of failing closed.
CREATE TABLE idempotency_keys (
  store_id      uuid NOT NULL,
  key           text NOT NULL CHECK (length(key) BETWEEN 1 AND 255),
  request_hash  bytea NOT NULL,
  response_code integer,
  response_body jsonb,
  created_at    timestamptz NOT NULL DEFAULT now(),
  expires_at    timestamptz NOT NULL DEFAULT now() + interval '24 hours',
  PRIMARY KEY (store_id, key)
);
CREATE INDEX idempotency_keys_expires_at_idx ON idempotency_keys (expires_at);

ALTER TABLE idempotency_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE idempotency_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON idempotency_keys
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE idempotency_keys;
DROP FUNCTION store_context_by_host(text);
DROP FUNCTION store_context_by_id(uuid);
DROP TABLE domains_index;
DROP TABLE stores;
DROP TYPE store_status;
DROP TABLE store_cells;
