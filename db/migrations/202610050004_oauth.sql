-- OAuth 2.1 / OIDC server storage for fosite (specs 01 §3). Global tables.
-- Token values are never stored: fosite hands us the token signature (an HMAC of
-- the opaque token, or the JWT signature), which is the lookup key.

-- +goose Up
CREATE TABLE oauth_clients (
  id                        text PRIMARY KEY,
  name                      text NOT NULL,
  client_type               text NOT NULL CHECK (client_type IN ('public', 'confidential')),
  secret_hash               text,                 -- argon2id PHC; NULL for public clients
  redirect_uris             text[] NOT NULL DEFAULT '{}',
  post_logout_redirect_uris text[] NOT NULL DEFAULT '{}',
  grant_types               text[] NOT NULL,
  response_types            text[] NOT NULL DEFAULT '{code}',
  scopes                    text[] NOT NULL,
  audience                  text[] NOT NULL DEFAULT '{}',
  first_party               boolean NOT NULL DEFAULT false,
  require_par               boolean NOT NULL DEFAULT false,
  owner_store_id            uuid,                 -- custom apps (module 30)
  created_at                timestamptz NOT NULL DEFAULT now(),
  updated_at                timestamptz NOT NULL DEFAULT now(),
  CHECK ((client_type = 'public') = (secret_hash IS NULL))
);
CREATE TRIGGER oauth_clients_set_updated_at BEFORE UPDATE ON oauth_clients FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One table per fosite storage kind; `request` is the sanitized serialized requester.
CREATE TABLE oauth_auth_codes (
  signature  text PRIMARY KEY,
  request_id text NOT NULL,
  active     boolean NOT NULL DEFAULT true,
  request    jsonb NOT NULL,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE oauth_access_tokens (
  signature  text PRIMARY KEY,
  request_id text NOT NULL,
  request    jsonb NOT NULL,
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX oauth_access_tokens_request_id_idx ON oauth_access_tokens (request_id);

-- request_id is constant across rotations: it is the token family. A replayed
-- (inactive) token revokes the whole family and its login session.
CREATE TABLE oauth_refresh_tokens (
  signature           text PRIMARY KEY,
  request_id          text NOT NULL,
  access_signature    text NOT NULL,
  active              boolean NOT NULL DEFAULT true,
  request             jsonb NOT NULL,
  client_id           text NOT NULL,
  user_id             uuid,
  session_id          uuid,
  expires_at          timestamptz NOT NULL, -- sliding (30 days from issue)
  absolute_expires_at timestamptz NOT NULL, -- 90 days from the family's first token
  -- active=false with revoked_at NULL means "rotated": presenting it again is reuse.
  -- revoked_at set means logged out / revoked: rejected without a reuse alarm.
  revoked_at          timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX oauth_refresh_tokens_request_id_idx ON oauth_refresh_tokens (request_id);
CREATE INDEX oauth_refresh_tokens_session_id_idx ON oauth_refresh_tokens (session_id) WHERE active;

CREATE TABLE oauth_pkce (
  signature  text PRIMARY KEY,
  request    jsonb NOT NULL,
  expires_at timestamptz NOT NULL
);

CREATE TABLE oauth_oidc (
  signature  text PRIMARY KEY,
  request    jsonb NOT NULL,
  expires_at timestamptz NOT NULL
);

CREATE TABLE oauth_par (
  request_uri text PRIMARY KEY,
  request     jsonb NOT NULL,
  expires_at  timestamptz NOT NULL
);

-- Client assertion JWT ids already used (replay protection for private_key_jwt).
CREATE TABLE oauth_jti_denylist (
  jti        text PRIMARY KEY,
  expires_at timestamptz NOT NULL
);

-- ES256 signing keys. Private keys are envelope-encrypted. The newest active key
-- signs; the previous one stays in JWKS so in-flight tokens still verify.
CREATE TABLE oauth_signing_keys (
  kid                   text PRIMARY KEY,
  alg                   text NOT NULL DEFAULT 'ES256',
  private_key_encrypted bytea NOT NULL,
  public_jwk            jsonb NOT NULL,
  created_at            timestamptz NOT NULL DEFAULT now(),
  retired_at            timestamptz
);

-- Remembered consent for non-first-party clients.
CREATE TABLE oauth_consents (
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  client_id  text NOT NULL REFERENCES oauth_clients (id) ON DELETE CASCADE,
  scopes     text[] NOT NULL,
  granted_at timestamptz NOT NULL DEFAULT now(),
  revoked_at timestamptz,
  PRIMARY KEY (user_id, client_id)
);

REVOKE ALL ON oauth_clients, oauth_auth_codes, oauth_access_tokens, oauth_refresh_tokens, oauth_pkce,
  oauth_oidc, oauth_par, oauth_jti_denylist, oauth_signing_keys, oauth_consents FROM sooquna_app, sooquna_readonly;

-- First-party clients (the admin SPA) are upserted by the api at boot from config,
-- so each environment registers only its own redirect URIs.

-- +goose Down
DROP TABLE oauth_consents;
DROP TABLE oauth_signing_keys;
DROP TABLE oauth_jti_denylist;
DROP TABLE oauth_par;
DROP TABLE oauth_oidc;
DROP TABLE oauth_pkce;
DROP TABLE oauth_refresh_tokens;
DROP TABLE oauth_access_tokens;
DROP TABLE oauth_auth_codes;
DROP TABLE oauth_clients;
