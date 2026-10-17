-- Ops console core (spec 31 §3): operators, devices, sessions, the
-- append-only audit, support sessions, store notes and enforcement log.
-- Only sooquna_platform (ops-api) can reach these tables; the app roles
-- can't even read them (granted by default privileges, revoked below).

-- +goose Up
CREATE TABLE ops_users (
  id               uuid PRIMARY KEY,
  email            citext NOT NULL UNIQUE,
  name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
  role             text NOT NULL CHECK (role IN ('superadmin', 'support', 'finance', 'trust_safety', 'engineer_readonly')),
  status           text NOT NULL DEFAULT 'invited' CHECK (status IN ('invited', 'active', 'disabled')),
  -- One-time code to register the first security key (shown once, 24 h).
  setup_code_hash  bytea,
  setup_expires_at timestamptz,
  created_by       uuid REFERENCES ops_users (id),
  created_at       timestamptz NOT NULL DEFAULT now(),
  last_login_at    timestamptz,
  version          integer NOT NULL DEFAULT 1
);

CREATE TABLE ops_webauthn_credentials (
  id            text PRIMARY KEY,               -- base64url credential id
  ops_user_id   uuid NOT NULL REFERENCES ops_users (id),
  name          text NOT NULL DEFAULT 'Security key',
  credential    jsonb NOT NULL,                 -- go-webauthn Credential
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_used_at  timestamptz
);
CREATE INDEX ops_webauthn_user_idx ON ops_webauthn_credentials (ops_user_id);

CREATE TABLE ops_devices (
  id                 uuid PRIMARY KEY,
  ops_user_id        uuid NOT NULL REFERENCES ops_users (id),
  name               text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
  device_fingerprint text NOT NULL UNIQUE,     -- sha256 of the device key (SPKI), hex
  csr_pem            text NOT NULL,
  client_cert_serial text UNIQUE,              -- hex, set on approval
  cert_not_after     timestamptz,
  os                 text NOT NULL DEFAULT '',
  status             text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'revoked', 'rejected')),
  requested_at       timestamptz NOT NULL DEFAULT now(),
  enrolled_by        uuid REFERENCES ops_users (id),
  enrolled_at        timestamptz,
  revoked_by         uuid REFERENCES ops_users (id),
  revoked_at         timestamptz,
  last_seen_at       timestamptz,
  version            integer NOT NULL DEFAULT 1
);
CREATE INDEX ops_devices_user_idx ON ops_devices (ops_user_id);

CREATE TABLE ops_sessions (
  id           uuid PRIMARY KEY,
  token_hash   bytea NOT NULL UNIQUE,
  ops_user_id  uuid NOT NULL REFERENCES ops_users (id),
  device_id    uuid NOT NULL REFERENCES ops_devices (id),
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  revoked_at   timestamptz
);
CREATE INDEX ops_sessions_user_idx ON ops_sessions (ops_user_id, created_at DESC);

-- Single-use proof of a fresh security-key touch for one destructive action.
CREATE TABLE ops_reauth_tokens (
  token_hash bytea PRIMARY KEY,
  session_id uuid NOT NULL REFERENCES ops_sessions (id),
  action     text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  used_at    timestamptz
);

-- The audit: every request and action, before it runs. Append-only and
-- hash-chained (hash = sha256(prev_hash || row)).
CREATE TABLE ops_audit_events (
  seq          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  id           uuid NOT NULL UNIQUE,
  occurred_at  timestamptz NOT NULL DEFAULT now(),
  ops_user_id  uuid,                       -- NULL before sign-in (handshakes, failed logins)
  device_id    uuid,
  session_id   uuid,
  action       text NOT NULL,
  outcome      text NOT NULL CHECK (outcome IN ('attempt', 'succeeded', 'failed', 'denied')),
  target_type  text NOT NULL DEFAULT '',
  target_id    text NOT NULL DEFAULT '',
  reason       text NOT NULL DEFAULT '',
  ticket_ref   text NOT NULL DEFAULT '',
  ip           text NOT NULL DEFAULT '',
  details      jsonb NOT NULL DEFAULT '{}',
  prev_hash    bytea,
  hash         bytea NOT NULL
);
CREATE INDEX ops_audit_target_idx ON ops_audit_events (target_type, target_id, occurred_at DESC);
CREATE INDEX ops_audit_user_idx ON ops_audit_events (ops_user_id, occurred_at DESC);

-- +goose StatementBegin
CREATE FUNCTION ops_audit_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'ops_audit_events is append-only';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER ops_audit_no_update BEFORE UPDATE OR DELETE ON ops_audit_events
  FOR EACH ROW EXECUTE FUNCTION ops_audit_append_only();
CREATE TRIGGER ops_audit_no_truncate BEFORE TRUNCATE ON ops_audit_events
  FOR EACH STATEMENT EXECUTE FUNCTION ops_audit_append_only();

-- Support sessions ("Login as store staff").
CREATE TABLE impersonation_sessions (
  id             uuid PRIMARY KEY,
  ops_user_id    uuid NOT NULL REFERENCES ops_users (id),
  device_id      uuid NOT NULL REFERENCES ops_devices (id),
  store_id       uuid NOT NULL REFERENCES stores (id),
  user_id        uuid NOT NULL REFERENCES users (id),   -- the staff member acted as
  reason         text NOT NULL CHECK (length(reason) BETWEEN 10 AND 1000),
  ticket_ref     text NOT NULL CHECK (length(ticket_ref) BETWEEN 2 AND 120),
  requested_mode text NOT NULL CHECK (requested_mode IN ('read', 'write')),
  mode           text NOT NULL CHECK (mode IN ('read', 'write')),
  status         text NOT NULL CHECK (status IN ('pending_approval', 'active', 'ended', 'expired', 'rejected')),
  approved_by    uuid REFERENCES ops_users (id),
  approved_at    timestamptz,
  started_at     timestamptz,
  expires_at     timestamptz,
  ended_at       timestamptz,
  ended_reason   text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  CHECK (approved_by IS NULL OR approved_by <> ops_user_id)   -- a second operator approves writing
);
CREATE INDEX impersonation_store_idx ON impersonation_sessions (store_id, created_at DESC);
CREATE INDEX impersonation_open_idx ON impersonation_sessions (status) WHERE status IN ('pending_approval', 'active');

CREATE TABLE store_notes (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  ops_user_id uuid NOT NULL REFERENCES ops_users (id),
  body        text NOT NULL CHECK (length(body) BETWEEN 1 AND 10000),
  pinned      boolean NOT NULL DEFAULT false,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);

-- Takedowns and warnings under the acceptable use policy.
CREATE TABLE aup_enforcements (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  action      text NOT NULL CHECK (action IN ('warning', 'takedown', 'restore')),
  template    text NOT NULL,
  notice      text NOT NULL,
  flag_id     uuid,
  ops_user_id uuid NOT NULL REFERENCES ops_users (id),
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);

CREATE TABLE ops_canned_responses (
  id         uuid PRIMARY KEY,
  title      text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
  category   text NOT NULL DEFAULT 'general',
  body       text NOT NULL CHECK (length(body) BETWEEN 1 AND 10000),
  created_by uuid REFERENCES ops_users (id),
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- Store deletion: export, scheduled purge, verification report.
CREATE TABLE store_deletions (
  store_id      uuid PRIMARY KEY REFERENCES stores (id),
  status        text NOT NULL CHECK (status IN ('scheduled', 'exporting', 'exported', 'purging', 'purged', 'cancelled', 'failed')),
  purge_after   timestamptz NOT NULL,
  export_key    text NOT NULL DEFAULT '',
  export_bytes  bigint NOT NULL DEFAULT 0,
  report        jsonb NOT NULL DEFAULT '{}',
  error         text NOT NULL DEFAULT '',
  requested_by  uuid REFERENCES ops_users (id),
  approved_by   uuid REFERENCES ops_users (id),
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);

-- Tables with a store_id get the tenant pattern too (the platform role
-- bypasses it; the app role has no grants at all).
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['impersonation_sessions', 'store_notes', 'aup_enforcements', 'store_deletions']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
  FOREACH t IN ARRAY ARRAY['ops_users', 'ops_webauthn_credentials', 'ops_devices', 'ops_sessions', 'ops_reauth_tokens',
    'ops_audit_events', 'impersonation_sessions', 'store_notes', 'aup_enforcements', 'ops_canned_responses', 'store_deletions']
  LOOP
    EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_readonly', t);
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE UPDATE, DELETE, TRUNCATE ON ops_audit_events FROM sooquna_platform;
GRANT SELECT, INSERT ON ops_audit_events TO sooquna_platform;

-- +goose Down
DROP TABLE store_deletions;
DROP TABLE ops_canned_responses;
DROP TABLE aup_enforcements;
DROP TABLE store_notes;
DROP TABLE impersonation_sessions;
DROP TABLE ops_audit_events;
DROP FUNCTION ops_audit_append_only();
DROP TABLE ops_reauth_tokens;
DROP TABLE ops_sessions;
DROP TABLE ops_devices;
DROP TABLE ops_webauthn_credentials;
DROP TABLE ops_users;
