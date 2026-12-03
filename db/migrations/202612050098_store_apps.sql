-- Installed apps (specs-v2/43, pass 1): Sooquna's own apps — the optional
-- store features, payment providers and couriers — are installed from the
-- App Store and listed under Apps only once installed. The app list lives in
-- code (internal/appstore); a row exists once a store installs or uninstalls
-- one. Without a row an app is installed only if it comes pre-installed
-- (features on by default). Built-in features are always there.

-- +goose Up
CREATE TABLE store_apps (
  store_id     uuid NOT NULL REFERENCES stores (id),
  key          text NOT NULL CHECK (key ~ '^[a-z][a-z0-9_]{1,40}$'),
  installed    boolean NOT NULL,
  installed_at timestamptz,
  updated_by   text NOT NULL DEFAULT '',
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, key)
);
CREATE TRIGGER store_apps_set_updated_at BEFORE UPDATE ON store_apps FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE store_apps ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_apps FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_apps
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Existing stores keep everything they use: features they switched on,
-- payment providers and couriers they set up.
INSERT INTO store_apps (store_id, key, installed, installed_at, updated_by)
SELECT store_id, key, true, coalesce(enabled_at, now()), 'migration' FROM store_features WHERE enabled
ON CONFLICT DO NOTHING;
INSERT INTO store_apps (store_id, key, installed, installed_at, updated_by)
SELECT store_id, provider, true, created_at, 'migration' FROM payment_providers
WHERE provider NOT IN ('cod', 'bank_transfer', 'manual') AND (enabled OR credentials_enc IS NOT NULL)
ON CONFLICT DO NOTHING;
INSERT INTO store_apps (store_id, key, installed, installed_at, updated_by)
SELECT store_id, carrier, true, created_at, 'migration' FROM carrier_accounts
WHERE enabled OR credentials_enc IS NOT NULL
ON CONFLICT DO NOTHING;

-- +goose Down
DROP TABLE store_apps;
