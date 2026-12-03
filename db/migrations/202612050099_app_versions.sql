-- Third-party apps (specs-v2/43, pass 2): partner apps get versions — an
-- immutable bundle with its sooquna.app.toml manifest and extensions (theme
-- app blocks and embeds, admin links) — released to the stores that
-- installed them. Stores pin the version they run: a release that asks for
-- more access waits for the merchant's approval.

-- +goose Up
ALTER TABLE partner_apps
  ADD COLUMN handle text CHECK (handle ~ '^[a-z0-9][a-z0-9-]{1,48}[a-z0-9]$'),
  -- unlisted: anyone with the install link; custom: one store only; public:
  -- listed in the App Store after review (a later pass).
  ADD COLUMN distribution text NOT NULL DEFAULT 'unlisted' CHECK (distribution IN ('unlisted', 'custom', 'public')),
  ADD COLUMN custom_store_id uuid REFERENCES stores (id),
  ADD COLUMN current_version_id uuid,
  -- Platform staff can switch an app off everywhere (31's kill switch).
  ADD COLUMN disabled_at timestamptz,
  ADD COLUMN disabled_reason text NOT NULL DEFAULT '',
  ADD CONSTRAINT partner_apps_custom_store CHECK ((distribution = 'custom') = (custom_store_id IS NOT NULL));
UPDATE partner_apps SET handle = left(trim(BOTH '-' FROM regexp_replace(lower(name), '[^a-z0-9]+', '-', 'g')), 40) || '-' || left(replace(id::text, '-', ''), 6);
UPDATE partner_apps SET handle = 'app-' || left(replace(id::text, '-', ''), 12) WHERE handle !~ '^[a-z0-9][a-z0-9-]{1,48}[a-z0-9]$';
ALTER TABLE partner_apps ALTER COLUMN handle SET NOT NULL;
CREATE UNIQUE INDEX partner_apps_handle_idx ON partner_apps (handle);

CREATE TABLE app_versions (
  id             uuid PRIMARY KEY,
  partner_app_id uuid NOT NULL REFERENCES partner_apps (id) ON DELETE CASCADE,
  version        text NOT NULL CHECK (version ~ '^\d+\.\d+\.\d+$'),
  message        text NOT NULL DEFAULT '' CHECK (length(message) <= 2000),
  manifest       jsonb NOT NULL,              -- the parsed sooquna.app.toml
  checks         jsonb NOT NULL DEFAULT '[]', -- automated checks: [{key, status, detail}]
  status         text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'released')),
  file_count     integer NOT NULL DEFAULT 0,
  size_bytes     bigint NOT NULL DEFAULT 0,
  created_by     uuid,
  created_at     timestamptz NOT NULL DEFAULT now(),
  released_at    timestamptz,
  UNIQUE (partner_app_id, version)
);
ALTER TABLE partner_apps ADD CONSTRAINT partner_apps_current_version FOREIGN KEY (current_version_id) REFERENCES app_versions (id);

-- The bundle's files: extensions/theme/{blocks,embeds,assets,locales}/…
CREATE TABLE app_version_files (
  version_id uuid NOT NULL REFERENCES app_versions (id) ON DELETE CASCADE,
  path       text NOT NULL CHECK (length(path) BETWEEN 1 AND 300),
  content    bytea NOT NULL,
  sha256     text NOT NULL,
  PRIMARY KEY (version_id, path)
);

-- What a version adds to stores, from its manifest and bundle.
CREATE TABLE app_extensions (
  id          uuid PRIMARY KEY,
  version_id  uuid NOT NULL REFERENCES app_versions (id) ON DELETE CASCADE,
  kind        text NOT NULL CHECK (kind IN ('theme_block', 'theme_embed', 'admin_link')),
  handle      text NOT NULL,
  name        text NOT NULL,
  target      text NOT NULL DEFAULT '',     -- embeds: head | body; admin links: the app path
  config      jsonb NOT NULL DEFAULT '{}',  -- the block's or embed's schema (settings, default_on…)
  UNIQUE (version_id, kind, handle)
);
REVOKE ALL ON app_versions, app_version_files, app_extensions FROM sooquna_app, sooquna_readonly;

-- A store runs one version of each app it installed; a newer one that needs
-- more access waits in pending_version_id for the merchant's approval.
ALTER TABLE apps
  ADD COLUMN app_version_id uuid,
  ADD COLUMN pending_version_id uuid;

-- Webhooks the manifest declares are kept in step with the version.
ALTER TABLE webhook_subscriptions ADD COLUMN source text NOT NULL DEFAULT 'api' CHECK (source IN ('api', 'manifest'));

-- App embeds a store switched on or off, with their settings. Without a
-- row an embed follows its default_on.
CREATE TABLE store_app_embeds (
  store_id   uuid NOT NULL REFERENCES stores (id),
  app_id     uuid NOT NULL,
  handle     text NOT NULL,
  enabled    boolean NOT NULL,
  settings   jsonb NOT NULL DEFAULT '{}',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, app_id, handle),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER store_app_embeds_set_updated_at BEFORE UPDATE ON store_app_embeds FOR EACH ROW EXECUTE FUNCTION set_updated_at();
ALTER TABLE store_app_embeds ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_app_embeds FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_app_embeds
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE store_app_embeds;
ALTER TABLE webhook_subscriptions DROP COLUMN source;
ALTER TABLE apps DROP COLUMN app_version_id, DROP COLUMN pending_version_id;
ALTER TABLE partner_apps DROP CONSTRAINT partner_apps_current_version;
DROP TABLE app_extensions;
DROP TABLE app_version_files;
DROP TABLE app_versions;
DROP INDEX partner_apps_handle_idx;
ALTER TABLE partner_apps DROP CONSTRAINT partner_apps_custom_store,
  DROP COLUMN handle, DROP COLUMN distribution, DROP COLUMN custom_store_id, DROP COLUMN current_version_id,
  DROP COLUMN disabled_at, DROP COLUMN disabled_reason;
