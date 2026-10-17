-- Plan versions, goodwill credits and promo codes (specs 29 §4, managed from
-- the ops console, 31). A plan family ("grow") has versions; subscribers stay
-- on their version until Sooquna migrates them, new signups get the newest
-- public one.

-- +goose Up
ALTER TABLE plans ADD COLUMN family text;
ALTER TABLE plans ADD COLUMN plan_version integer NOT NULL DEFAULT 1 CHECK (plan_version >= 1);
UPDATE plans SET family = key;
ALTER TABLE plans ALTER COLUMN family SET NOT NULL;
CREATE UNIQUE INDEX plans_family_version_idx ON plans (family, plan_version);

-- Credits applied to an organization's next platform invoices (29 consumes them).
CREATE TABLE billing_credits (
  id           uuid PRIMARY KEY,
  org_id       uuid NOT NULL REFERENCES organizations (id),
  store_id     uuid REFERENCES stores (id),     -- the store it was given for, if any
  amount_minor bigint NOT NULL CHECK (amount_minor > 0),
  used_minor   bigint NOT NULL DEFAULT 0 CHECK (used_minor >= 0),
  currency     char(3) NOT NULL,
  reason       text NOT NULL CHECK (length(reason) BETWEEN 3 AND 500),
  expires_at   timestamptz,
  created_by   text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  CHECK (used_minor <= amount_minor)
);
CREATE INDEX billing_credits_org_idx ON billing_credits (org_id, created_at DESC);

-- Promo codes for platform subscriptions ({"percent_off": 0-100, "amount_off_minor",
-- "months": n, "plans": [families], "first_subscription_only": bool}).
CREATE TABLE promo_codes (
  code            citext PRIMARY KEY CHECK (code ~* '^[a-z0-9_-]{3,40}$'),
  description     text NOT NULL DEFAULT '',
  rules           jsonb NOT NULL DEFAULT '{}',
  max_redemptions integer CHECK (max_redemptions > 0),
  redemptions     integer NOT NULL DEFAULT 0,
  expires_at      timestamptz,
  active          boolean NOT NULL DEFAULT true,
  created_by      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER promo_codes_set_updated_at BEFORE UPDATE ON promo_codes FOR EACH ROW EXECUTE FUNCTION set_updated_at();

REVOKE ALL ON billing_credits, promo_codes FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP TABLE promo_codes;
DROP TABLE billing_credits;
DROP INDEX plans_family_version_idx;
ALTER TABLE plans DROP COLUMN plan_version;
ALTER TABLE plans DROP COLUMN family;
