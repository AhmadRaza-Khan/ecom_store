-- Multi-store organizations (specs-v2/65): brands with several stores (a
-- store per country, or per brand) manage them together from the
-- organization admin. Access to stores is granted from org roles (store
-- memberships managed by the organization), products can sync one way from
-- a source store, policy templates push to stores, and every org action is
-- in the org audit log. Organizations are platform data (sooquna_platform
-- only); store data is read and written only store by store, under the
-- acting member's permissions there.

-- +goose Up
ALTER TABLE organizations ADD COLUMN reporting_currency char(3);
ALTER TABLE organizations ADD COLUMN fx_rates jsonb NOT NULL DEFAULT '{}';  -- {"AED": "0.99"}: 1 AED in the reporting currency
ALTER TABLE organizations ADD COLUMN require_mfa boolean NOT NULL DEFAULT false;

-- An org role: the store access it gives (a system role, or permissions).
CREATE TABLE org_access_roles (
  org_id      uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  id          uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  role_key    text,                        -- a store system role (03): admin, store_manager…
  permissions text[] NOT NULL DEFAULT '{}', -- or these permissions
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, id),
  UNIQUE (org_id, name),
  CHECK (role_key IS NOT NULL OR cardinality(permissions) > 0)
);
CREATE TRIGGER org_access_roles_set_updated_at BEFORE UPDATE ON org_access_roles FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Which stores an org member reaches, and with which org role.
CREATE TABLE org_member_store_access (
  org_id      uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  store_ref   uuid NOT NULL REFERENCES stores (id) ON DELETE CASCADE,
  org_role_id uuid NOT NULL,
  granted_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, user_id, store_ref),
  FOREIGN KEY (org_id, org_role_id) REFERENCES org_access_roles (org_id, id) ON DELETE CASCADE
);

-- Store memberships the organization manages: the store's own staff
-- screens can't change or remove them.
ALTER TABLE store_members ADD COLUMN managed_by_org uuid;

CREATE TABLE product_sync_links (
  org_id            uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  id                uuid NOT NULL,
  source_store      uuid NOT NULL REFERENCES stores (id) ON DELETE CASCADE,
  source_product_id uuid NOT NULL,
  target_store      uuid NOT NULL REFERENCES stores (id) ON DELETE CASCADE,
  target_product_id uuid,
  -- Field ownership: {"title": "source", "price": "target", …}; fields not
  -- listed follow the defaults (internal/orgs).
  field_ownership   jsonb NOT NULL DEFAULT '{}',
  -- The source-owned values as last written to the target, to tell a
  -- target-side edit (a conflict) from the source moving on.
  last_written      jsonb NOT NULL DEFAULT '{}',
  conflicts         jsonb NOT NULL DEFAULT '[]',
  status            text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'synced', 'conflict', 'error', 'paused')),
  error             text,
  needs_sync        boolean NOT NULL DEFAULT true,
  last_synced_at    timestamptz,
  created_by        uuid,
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, id),
  UNIQUE (source_store, source_product_id, target_store),
  CHECK (source_store <> target_store)
);
CREATE INDEX product_sync_links_due_idx ON product_sync_links (org_id) WHERE needs_sync AND status <> 'paused';
CREATE INDEX product_sync_links_source_idx ON product_sync_links (source_store, source_product_id);

CREATE TABLE org_settings_templates (
  org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  id         uuid NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('policies')),
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  payload    jsonb NOT NULL DEFAULT '{}',
  version    integer NOT NULL DEFAULT 1,
  pushed_at  timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, id)
);
CREATE TRIGGER org_settings_templates_set_updated_at BEFORE UPDATE ON org_settings_templates FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE org_audit_log (
  org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  id         uuid NOT NULL,
  actor_id   uuid,
  actor_name text NOT NULL DEFAULT '',
  action     text NOT NULL,
  store_ref  uuid,  -- the store it concerns (its own audit log has the detail)
  metadata   jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, id)
);
CREATE INDEX org_audit_log_list_idx ON org_audit_log (org_id, created_at DESC);

REVOKE ALL ON org_access_roles, org_member_store_access, product_sync_links, org_settings_templates, org_audit_log FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP TABLE org_audit_log;
DROP TABLE org_settings_templates;
DROP TABLE product_sync_links;
ALTER TABLE store_members DROP COLUMN managed_by_org;
DROP TABLE org_member_store_access;
DROP TABLE org_access_roles;
ALTER TABLE organizations DROP COLUMN require_mfa;
ALTER TABLE organizations DROP COLUMN fx_rates;
ALTER TABLE organizations DROP COLUMN reporting_currency;
