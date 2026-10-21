-- Ops sign-in credentials record what holds them (spec 31 §1, interim): a
-- USB security key, or a software key in the desktop app's keychain, allowed
-- only while OPS_ALLOW_SOFTWARE_KEYS=true. Turning that off makes software
-- credentials unusable at once.

-- +goose Up
ALTER TABLE ops_webauthn_credentials ADD COLUMN kind text NOT NULL DEFAULT 'security_key'
  CHECK (kind IN ('security_key', 'software'));

-- +goose Down
ALTER TABLE ops_webauthn_credentials DROP COLUMN kind;
