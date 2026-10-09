-- Authorization (specs 03): store membership, roles, invitations, ownership
-- transfer, and the append-only audit log.

-- +goose Up
CREATE TYPE member_kind AS ENUM ('owner', 'staff', 'collaborator');
CREATE TYPE member_status AS ENUM ('active', 'suspended');

-- Custom roles. System roles (Admin, Store Manager, ...) are versioned in code
-- (internal/authz) and referenced by key, not stored here.
CREATE TABLE roles (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  permissions text[] NOT NULL DEFAULT '{}',
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  version     integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, name)
);
CREATE TRIGGER roles_set_updated_at BEFORE UPDATE ON roles FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- role_key names a system role ("admin", "warehouse", ...); role_id a custom
-- role. At most one is set; neither means "custom permissions only".
CREATE TABLE store_members (
  store_id     uuid NOT NULL REFERENCES stores (id),
  user_id      uuid NOT NULL,          -- users.id (global realm; no cross-context FK)
  kind         member_kind NOT NULL,
  role_key     text,
  role_id      uuid,
  permissions  text[] NOT NULL DEFAULT '{}',
  location_ids uuid[],                 -- NULL = all locations
  status       member_status NOT NULL DEFAULT 'active',
  invited_by   uuid,
  invited_at   timestamptz,
  accepted_at  timestamptz,
  expires_at   timestamptz,            -- collaborators
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  version      integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, user_id),
  FOREIGN KEY (store_id, role_id) REFERENCES roles (store_id, id),
  CHECK (role_key IS NULL OR role_id IS NULL),
  CHECK (kind <> 'owner' OR (role_key IS NULL AND role_id IS NULL AND location_ids IS NULL))
);
CREATE UNIQUE INDEX store_members_one_owner_idx ON store_members (store_id) WHERE kind = 'owner';
CREATE INDEX store_members_role_idx ON store_members (store_id, role_id) WHERE role_id IS NOT NULL;
CREATE TRIGGER store_members_set_updated_at BEFORE UPDATE ON store_members FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE store_invitations (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  email        citext NOT NULL,
  role_key     text,
  role_id      uuid,
  permissions  text[] NOT NULL DEFAULT '{}',
  location_ids uuid[],
  token_hash   bytea NOT NULL UNIQUE,
  invited_by   uuid NOT NULL,
  expires_at   timestamptz NOT NULL,
  accepted_at  timestamptz,
  revoked_at   timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, role_id) REFERENCES roles (store_id, id),
  CHECK (role_key IS NULL OR role_id IS NULL)
);
CREATE UNIQUE INDEX store_invitations_pending_email_idx ON store_invitations (store_id, email)
  WHERE accepted_at IS NULL AND revoked_at IS NULL;

CREATE TABLE ownership_transfers (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  from_user_id uuid NOT NULL,
  to_user_id   uuid NOT NULL,
  token_hash   bytea NOT NULL UNIQUE,
  expires_at   timestamptz NOT NULL,
  accepted_at  timestamptz,
  cancelled_at timestamptz,
  -- Payout-related settings stay locked until then (specs 03 §3).
  cooling_until timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX ownership_transfers_pending_idx ON ownership_transfers (store_id)
  WHERE accepted_at IS NULL AND cancelled_at IS NULL;

-- Store audit log: partitioned monthly, append-only for the app role.
CREATE TABLE audit_events (
  store_id            uuid NOT NULL,
  id                  uuid NOT NULL,
  occurred_at         timestamptz NOT NULL DEFAULT now(),
  actor_type          text NOT NULL CHECK (actor_type IN ('user', 'api_client', 'customer', 'system', 'ops')),
  actor_id            text NOT NULL DEFAULT '',
  actor_name_snapshot text NOT NULL DEFAULT '',
  ip                  inet,
  user_agent          text NOT NULL DEFAULT '',
  request_id          text NOT NULL DEFAULT '',
  action              text NOT NULL,
  resource_type       text NOT NULL DEFAULT '',
  resource_id         text NOT NULL DEFAULT '',
  changes             jsonb,
  metadata            jsonb,
  PRIMARY KEY (store_id, occurred_at, id)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX audit_events_resource_idx ON audit_events (store_id, resource_type, resource_id, occurred_at DESC);
CREATE INDEX audit_events_actor_idx ON audit_events (store_id, actor_id, occurred_at DESC);
CREATE INDEX audit_events_action_idx ON audit_events (store_id, action, occurred_at DESC);

-- Platform audit log (accounts realm: logins, MFA changes, ...). Global.
CREATE TABLE platform_audit_events (
  id            uuid NOT NULL,
  occurred_at   timestamptz NOT NULL DEFAULT now(),
  actor_type    text NOT NULL,
  actor_id      text NOT NULL DEFAULT '',
  ip            inet,
  user_agent    text NOT NULL DEFAULT '',
  request_id    text NOT NULL DEFAULT '',
  action        text NOT NULL,
  resource_type text NOT NULL DEFAULT '',
  resource_id   text NOT NULL DEFAULT '',
  metadata      jsonb,
  security      boolean NOT NULL DEFAULT false,
  PRIMARY KEY (occurred_at, id)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX platform_audit_events_actor_idx ON platform_audit_events (actor_id, occurred_at DESC);

-- RLS on every tenant table (the partitioned parent; partitions are revoked from
-- the app roles so they can only be reached through the parent).
ALTER TABLE roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE roles FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON roles
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE store_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_members FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_members
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE store_invitations ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_invitations FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_invitations
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE ownership_transfers ENABLE ROW LEVEL SECURITY;
ALTER TABLE ownership_transfers FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON ownership_transfers
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_events FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON audit_events
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Append-only: no UPDATE/DELETE for anyone but the owner (retention job).
REVOKE UPDATE, DELETE, TRUNCATE ON audit_events FROM sooquna_app, sooquna_platform;
REVOKE ALL ON platform_audit_events FROM sooquna_app, sooquna_readonly;
REVOKE UPDATE, DELETE, TRUNCATE ON platform_audit_events FROM sooquna_platform;

-- Invitation and transfer acceptance: the accepting user is not yet a member, so
-- the app cannot know the store. These lookups return only the store id.
-- +goose StatementBegin
CREATE FUNCTION store_of_invitation(p_token_hash bytea) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id FROM store_invitations WHERE token_hash = p_token_hash;
$$;
CREATE FUNCTION store_of_ownership_transfer(p_token_hash bytea) RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id FROM ownership_transfers WHERE token_hash = p_token_hash;
$$;
-- Stores a user can access (store chooser, module 05). Narrow: ids only.
CREATE FUNCTION stores_of_user(p_user_id uuid) RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id FROM store_members
   WHERE user_id = p_user_id AND status = 'active' AND (expires_at IS NULL OR expires_at > now());
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_of_invitation(bytea), store_of_ownership_transfer(bytea), stores_of_user(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_of_invitation(bytea), store_of_ownership_transfer(bytea), stores_of_user(uuid) TO sooquna_app, sooquna_platform;

-- Generic monthly partition maintenance (SECURITY DEFINER: the worker does not
-- own the tables). New partitions are revoked from the app roles so rows can
-- only be reached through the RLS-protected parent.
-- +goose StatementBegin
CREATE FUNCTION ensure_monthly_partitions(p_table text, from_month date, months int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  m date;
  part text;
BEGIN
  IF p_table NOT IN ('audit_events', 'platform_audit_events') THEN
    RAISE EXCEPTION 'table % is not managed', p_table;
  END IF;
  FOR i IN 0 .. months - 1 LOOP
    m := date_trunc('month', from_month)::date + make_interval(months => i);
    part := p_table || '_' || to_char(m, 'YYYYMM');
    IF to_regclass(part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
                     part, p_table, m, (m + interval '1 month')::date);
      EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
    END IF;
  END LOOP;
END;
$$;

CREATE FUNCTION drop_monthly_partitions(p_table text, keep_days int) RETURNS SETOF text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  part text;
  month_start date;
BEGIN
  IF p_table NOT IN ('audit_events', 'platform_audit_events') THEN
    RAISE EXCEPTION 'table % is not managed', p_table;
  END IF;
  FOR part IN
    SELECT c.relname FROM pg_inherits i
      JOIN pg_class c ON c.oid = i.inhrelid
      JOIN pg_class p ON p.oid = i.inhparent
     WHERE p.relname = p_table AND c.relname ~ ('^' || p_table || '_[0-9]{6}$')
  LOOP
    month_start := to_date(right(part, 6), 'YYYYMM');
    IF (month_start + interval '1 month') < now() - make_interval(days => keep_days) THEN
      EXECUTE format('DROP TABLE %I', part);
      RETURN NEXT part;
    END IF;
  END LOOP;
END;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION ensure_monthly_partitions(text, date, int), drop_monthly_partitions(text, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ensure_monthly_partitions(text, date, int), drop_monthly_partitions(text, int) TO sooquna_platform;

SELECT ensure_monthly_partitions('audit_events', (now() - interval '1 month')::date, 4);
SELECT ensure_monthly_partitions('platform_audit_events', (now() - interval '1 month')::date, 4);

-- +goose Down
DROP FUNCTION drop_monthly_partitions(text, int);
DROP FUNCTION ensure_monthly_partitions(text, date, int);
DROP FUNCTION stores_of_user(uuid);
DROP FUNCTION store_of_ownership_transfer(bytea);
DROP FUNCTION store_of_invitation(bytea);
DROP TABLE platform_audit_events;
DROP TABLE audit_events;
DROP TABLE ownership_transfers;
DROP TABLE store_invitations;
DROP TABLE store_members;
DROP TABLE roles;
DROP TYPE member_status;
DROP TYPE member_kind;
