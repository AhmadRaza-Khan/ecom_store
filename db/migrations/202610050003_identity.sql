-- Platform identity realm (specs 01 §5). Global tables: no store_id, no RLS.
-- Only sooquna_platform may access them; the app role is revoked below.

-- +goose Up
CREATE TYPE user_status AS ENUM ('active', 'suspended', 'deleted');

CREATE TABLE users (
  id                uuid PRIMARY KEY,
  email             citext NOT NULL UNIQUE CHECK (length(email) <= 254 AND email ~ '^[^@\s]+@[^@\s]+$'),
  email_verified_at timestamptz,
  name              text NOT NULL DEFAULT '' CHECK (length(name) <= 255),
  locale            text NOT NULL DEFAULT 'en',
  timezone          text NOT NULL DEFAULT 'UTC',
  avatar_asset_id   uuid,
  status            user_status NOT NULL DEFAULT 'active',
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  version           integer NOT NULL DEFAULT 1
);
CREATE TRIGGER users_set_updated_at BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- PHC string ($argon2id$v=19$m=...,t=...,p=...$salt$hash) carries the parameters.
CREATE TABLE user_passwords (
  user_id    uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  hash       text NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_identities (
  id               uuid PRIMARY KEY,
  user_id          uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  provider         text NOT NULL CHECK (provider IN ('google', 'apple')),
  provider_subject text NOT NULL,
  email            citext,
  created_at       timestamptz NOT NULL DEFAULT now(),
  UNIQUE (provider, provider_subject)
);
CREATE INDEX user_identities_user_id_idx ON user_identities (user_id);

CREATE TABLE user_mfa_totp (
  user_id          uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  secret_encrypted bytea NOT NULL,
  confirmed_at     timestamptz,
  last_used_step   bigint NOT NULL DEFAULT 0, -- rejects replay of an already used code
  created_at       timestamptz NOT NULL DEFAULT now()
);

-- credential holds the go-webauthn Credential (flags, authenticator data) as JSON;
-- queried fields are real columns.
CREATE TABLE user_webauthn_credentials (
  id            uuid PRIMARY KEY,
  user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  credential_id bytea NOT NULL UNIQUE,
  credential    jsonb NOT NULL,
  sign_count    bigint NOT NULL DEFAULT 0,
  nickname      text NOT NULL DEFAULT '' CHECK (length(nickname) <= 100),
  is_passkey    boolean NOT NULL,
  last_used_at  timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_webauthn_credentials_user_id_idx ON user_webauthn_credentials (user_id);

CREATE TABLE user_recovery_codes (
  id         uuid PRIMARY KEY,
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  code_hash  text NOT NULL, -- argon2id PHC
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_recovery_codes_user_id_idx ON user_recovery_codes (user_id) WHERE used_at IS NULL;

-- Login sessions on accounts.sooquna.com. The cookie holds a random token; only its
-- SHA-256 is stored. OAuth tokens carry the session id as `sid`.
CREATE TABLE user_sessions (
  id            uuid PRIMARY KEY,
  user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  token_hash    bytea NOT NULL UNIQUE,
  ip            inet,
  user_agent    text NOT NULL DEFAULT '',
  device_hash   bytea,              -- SHA-256 of the long-lived device cookie (new-device alerts)
  amr           text[] NOT NULL,
  auth_time     timestamptz NOT NULL, -- last (re-)authentication, for step-up
  mfa_at        timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_seen_at  timestamptz NOT NULL DEFAULT now(),
  idle_expires_at     timestamptz NOT NULL,
  absolute_expires_at timestamptz NOT NULL,
  revoked_at    timestamptz,
  revoke_reason text
);
CREATE INDEX user_sessions_user_id_idx ON user_sessions (user_id) WHERE revoked_at IS NULL;
CREATE INDEX user_sessions_user_device_idx ON user_sessions (user_id, device_hash);

CREATE TYPE auth_token_purpose AS ENUM ('verify_email', 'reset_password', 'change_email', 'revert_email_change', 'invite');

CREATE TABLE auth_tokens (
  id         uuid PRIMARY KEY,
  user_id    uuid REFERENCES users (id) ON DELETE CASCADE,
  purpose    auth_token_purpose NOT NULL,
  token_hash bytea NOT NULL UNIQUE,
  payload    jsonb NOT NULL DEFAULT '{}',
  expires_at timestamptz NOT NULL,
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX auth_tokens_user_purpose_idx ON auth_tokens (user_id, purpose) WHERE used_at IS NULL;

-- Partitioned monthly, 90 days retention (partitions maintained by a worker job).
CREATE TABLE login_attempts (
  id         uuid NOT NULL,
  email      citext NOT NULL,
  user_id    uuid,
  ip         inet,
  success    boolean NOT NULL,
  reason     text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (id, created_at)
) PARTITION BY RANGE (created_at);
CREATE INDEX login_attempts_email_created_idx ON login_attempts (email, created_at);

-- Partition maintenance runs from the worker (sooquna_platform), which does not own
-- the table, so it goes through these narrow SECURITY DEFINER functions.
-- +goose StatementBegin
-- Creates monthly partitions from the month of `from_month` for `months` months.
CREATE FUNCTION ensure_login_attempt_partitions(from_month date, months int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  m date;
BEGIN
  FOR i IN 0 .. months - 1 LOOP
    m := date_trunc('month', from_month)::date + make_interval(months => i);
    EXECUTE format(
      'CREATE TABLE IF NOT EXISTS %I PARTITION OF login_attempts FOR VALUES FROM (%L) TO (%L)',
      'login_attempts_' || to_char(m, 'YYYYMM'), m, (m + interval '1 month')::date);
  END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
-- Drops monthly partitions that end before now() - keep_days. Returns their names.
CREATE FUNCTION drop_old_login_attempt_partitions(keep_days int) RETURNS SETOF text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  part text;
  month_start date;
BEGIN
  FOR part IN
    SELECT c.relname FROM pg_inherits i
      JOIN pg_class c ON c.oid = i.inhrelid
      JOIN pg_class p ON p.oid = i.inhparent
     WHERE p.relname = 'login_attempts' AND c.relname ~ '^login_attempts_[0-9]{6}$'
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

REVOKE ALL ON FUNCTION ensure_login_attempt_partitions(date, int), drop_old_login_attempt_partitions(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ensure_login_attempt_partitions(date, int), drop_old_login_attempt_partitions(int) TO sooquna_platform;

SELECT ensure_login_attempt_partitions((now() - interval '1 month')::date, 4);

REVOKE ALL ON users, user_passwords, user_identities, user_mfa_totp, user_webauthn_credentials,
  user_recovery_codes, user_sessions, auth_tokens, login_attempts FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP TABLE login_attempts;
DROP FUNCTION drop_old_login_attempt_partitions(int);
DROP FUNCTION ensure_login_attempt_partitions(date, int);
DROP TABLE auth_tokens;
DROP TYPE auth_token_purpose;
DROP TABLE user_sessions;
DROP TABLE user_recovery_codes;
DROP TABLE user_webauthn_credentials;
DROP TABLE user_mfa_totp;
DROP TABLE user_identities;
DROP TABLE user_passwords;
DROP TABLE users;
DROP TYPE user_status;
