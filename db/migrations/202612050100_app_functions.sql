-- App functions (specs-v2/43, pass 3): WebAssembly modules an app version
-- ships under extensions/functions/<handle>/, run by checkout at its
-- extension targets (discounts, validation, cart transform, delivery and
-- payment customization, fulfillment constraints).

-- +goose Up
ALTER TABLE app_extensions DROP CONSTRAINT app_extensions_kind_check;
ALTER TABLE app_extensions ADD CONSTRAINT app_extensions_kind_check
  CHECK (kind IN ('theme_block', 'theme_embed', 'admin_link', 'function'));

-- A store's choice for each function of the apps it installed: on or off,
-- its settings, and the order functions at the same target run in (lower
-- first). Without a row a function follows its default_on.
CREATE TABLE store_function_configs (
  store_id   uuid NOT NULL REFERENCES stores (id),
  app_id     uuid NOT NULL,
  handle     text NOT NULL,
  enabled    boolean NOT NULL,
  settings   jsonb NOT NULL DEFAULT '{}',
  priority   integer NOT NULL DEFAULT 0 CHECK (priority BETWEEN -1000 AND 1000),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, app_id, handle),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER store_function_configs_set_updated_at BEFORE UPDATE ON store_function_configs FOR EACH ROW EXECUTE FUNCTION set_updated_at();
ALTER TABLE store_function_configs ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_function_configs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_function_configs
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Function runs that failed or were slow, for the app's developer (the
-- partner dashboard). No input is kept: it holds buyers' data. Kept 30 days.
CREATE TABLE app_function_runs (
  id             uuid PRIMARY KEY,
  partner_app_id uuid NOT NULL REFERENCES partner_apps (id) ON DELETE CASCADE,
  version_id     uuid NOT NULL REFERENCES app_versions (id) ON DELETE CASCADE,
  store_id       uuid NOT NULL REFERENCES stores (id) ON DELETE CASCADE,
  handle         text NOT NULL,
  target         text NOT NULL,
  outcome        text NOT NULL CHECK (outcome IN ('error', 'timeout', 'invalid_answer', 'slow')),
  duration_us    integer NOT NULL DEFAULT 0,
  input_bytes    integer NOT NULL DEFAULT 0,
  detail         text NOT NULL DEFAULT '',
  logs           text NOT NULL DEFAULT '', -- what the function wrote to stderr (4 KB)
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX app_function_runs_app_idx ON app_function_runs (partner_app_id, created_at DESC);
CREATE INDEX app_function_runs_created_idx ON app_function_runs (created_at);
REVOKE ALL ON app_function_runs FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP TABLE app_function_runs;
DROP TABLE store_function_configs;
DELETE FROM app_extensions WHERE kind = 'function';
ALTER TABLE app_extensions DROP CONSTRAINT app_extensions_kind_check;
ALTER TABLE app_extensions ADD CONSTRAINT app_extensions_kind_check
  CHECK (kind IN ('theme_block', 'theme_embed', 'admin_link'));
