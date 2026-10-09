-- Organizations & partners (specs 05) and plans/subscriptions (specs 29, trial
-- stage). Global tables (sooquna_platform). Tables with a store_id column here are
-- on the RLS lint allowlist: they are platform-owned, not merchant data.

-- +goose Up
ALTER TABLE users ADD COLUMN country char(2);
ALTER TABLE users ADD COLUMN phone text CHECK (phone IS NULL OR phone ~ '^\+[1-9][0-9]{6,14}$');
ALTER TABLE users ADD COLUMN onboarded_at timestamptz;

CREATE TYPE org_type AS ENUM ('merchant', 'partner');
CREATE TYPE partner_status AS ENUM ('pending', 'approved', 'suspended');
CREATE TYPE org_role AS ENUM ('owner', 'admin', 'builder', 'finance');

CREATE TABLE organizations (
  id             uuid PRIMARY KEY,
  type           org_type NOT NULL,
  name           text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  country        char(2),
  billing_email  citext,
  tax_id         text,
  address        jsonb NOT NULL DEFAULT '{}',
  referral_code  text NOT NULL UNIQUE,
  partner_status partner_status,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1,
  CHECK ((type = 'partner') = (partner_status IS NOT NULL))
);
CREATE TRIGGER organizations_set_updated_at BEFORE UPDATE ON organizations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE organization_members (
  org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  role       org_role NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (org_id, user_id)
);
CREATE INDEX organization_members_user_idx ON organization_members (user_id);
CREATE UNIQUE INDEX organization_members_one_owner_idx ON organization_members (org_id) WHERE role = 'owner';

CREATE TABLE organization_invitations (
  id         uuid PRIMARY KEY,
  org_id     uuid NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
  email      citext NOT NULL,
  role       org_role NOT NULL CHECK (role <> 'owner'),
  token_hash bytea NOT NULL UNIQUE,
  invited_by uuid NOT NULL,
  expires_at timestamptz NOT NULL,
  accepted_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE partner_profiles (
  org_id                   uuid PRIMARY KEY REFERENCES organizations (id) ON DELETE CASCADE,
  website                  text,
  services                 text[] NOT NULL DEFAULT '{}',
  team_size                text,
  agreement_version        text NOT NULL,
  agreement_accepted_at    timestamptz NOT NULL,
  agreement_ip             inet,
  payout_details_encrypted bytea,
  approved_by_ops          uuid,
  approved_at              timestamptz
);

CREATE TABLE merchant_profiles (
  user_id      uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  selling_now  boolean,
  selling_where text[] NOT NULL DEFAULT '{}',
  revenue_band text,
  industry     text,
  created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE signup_attribution (
  user_id         uuid PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
  signup_type     org_type NOT NULL DEFAULT 'merchant',
  utm             jsonb NOT NULL DEFAULT '{}',
  referral_org_id uuid REFERENCES organizations (id),
  landing_url     text,
  first_seen_at   timestamptz NOT NULL DEFAULT now()
);

-- Stores belong to an organization (specs 05/06). Nullable during expand:
-- rows created before this migration get an org lazily.
ALTER TABLE stores ADD COLUMN org_id uuid REFERENCES organizations (id);
ALTER TABLE stores ADD COLUMN is_development boolean NOT NULL DEFAULT false;
ALTER TABLE stores ADD COLUMN created_by uuid;
CREATE INDEX stores_org_idx ON stores (org_id);

CREATE TYPE collab_status AS ENUM ('pending', 'approved', 'declined', 'expired', 'revoked');
CREATE TABLE collaborator_requests (
  id                   uuid PRIMARY KEY,
  store_id             uuid NOT NULL REFERENCES stores (id),
  partner_org_id       uuid NOT NULL REFERENCES organizations (id),
  requested_by_user_id uuid NOT NULL,
  permissions          text[] NOT NULL,
  message              text NOT NULL DEFAULT '' CHECK (length(message) <= 2000),
  status               collab_status NOT NULL DEFAULT 'pending',
  decided_by           uuid,
  decided_at           timestamptz,
  expires_at           timestamptz NOT NULL,
  created_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX collaborator_requests_store_idx ON collaborator_requests (store_id, status);
CREATE UNIQUE INDEX collaborator_requests_pending_idx ON collaborator_requests (store_id, partner_org_id) WHERE status = 'pending';

CREATE TYPE transfer_status AS ENUM ('pending', 'accepted', 'cancelled', 'expired');
CREATE TABLE store_transfers (
  id          uuid PRIMARY KEY,
  store_id    uuid NOT NULL REFERENCES stores (id),
  from_org_id uuid NOT NULL REFERENCES organizations (id),
  to_email    citext NOT NULL,
  to_org_id   uuid REFERENCES organizations (id),
  token_hash  bytea NOT NULL UNIQUE,
  keep_collaborator boolean NOT NULL DEFAULT true,
  status      transfer_status NOT NULL DEFAULT 'pending',
  expires_at  timestamptz NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  accepted_at timestamptz
);
CREATE UNIQUE INDEX store_transfers_pending_idx ON store_transfers (store_id) WHERE status = 'pending';

CREATE TABLE partner_referrals (
  id             uuid PRIMARY KEY,
  partner_org_id uuid NOT NULL REFERENCES organizations (id),
  store_id       uuid NOT NULL REFERENCES stores (id),
  source         text NOT NULL CHECK (source IN ('transfer', 'link')),
  share_percent  numeric(5,2) NOT NULL,
  share_months   integer NOT NULL,
  started_at     timestamptz NOT NULL DEFAULT now(),
  ends_at        timestamptz NOT NULL,
  UNIQUE (store_id)
);

CREATE TYPE earning_status AS ENUM ('accrued', 'payable', 'paid', 'reversed');
CREATE TABLE partner_earnings (
  id                  uuid PRIMARY KEY,
  partner_org_id      uuid NOT NULL REFERENCES organizations (id),
  store_id            uuid NOT NULL REFERENCES stores (id),
  platform_invoice_id uuid,
  amount_minor        bigint NOT NULL,
  currency            char(3) NOT NULL,
  status              earning_status NOT NULL DEFAULT 'accrued',
  payout_id           uuid,
  created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE partner_payouts (
  id             uuid PRIMARY KEY,
  partner_org_id uuid NOT NULL REFERENCES organizations (id),
  amount_minor   bigint NOT NULL,
  currency       char(3) NOT NULL,
  period         text NOT NULL,
  status         text NOT NULL,
  reference      text,
  paid_at        timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now()
);

-- Store chooser: memberships by user (05 §3: < 300ms p95 for 500 stores).
CREATE INDEX store_members_user_idx ON store_members (user_id);

-- Store chooser "last opened" (05 §3).
CREATE TABLE user_store_visits (
  user_id        uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  store_id       uuid NOT NULL REFERENCES stores (id),
  last_opened_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, store_id)
);

-- ---------- billing (specs 29) ----------
CREATE TABLE plans (
  id             uuid PRIMARY KEY,
  key            text NOT NULL UNIQUE,
  name           text NOT NULL,
  interval       text NOT NULL CHECK (interval IN ('month', 'year')),
  price_minor    bigint NOT NULL CHECK (price_minor >= 0),
  currency       char(3) NOT NULL DEFAULT 'USD',
  features       jsonb NOT NULL DEFAULT '{}',
  limits         jsonb NOT NULL DEFAULT '{}',
  active         boolean NOT NULL DEFAULT true,
  visible_public boolean NOT NULL DEFAULT true,
  sort           integer NOT NULL DEFAULT 0,
  created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TYPE subscription_status AS ENUM ('trialing', 'active', 'past_due', 'frozen', 'paused', 'cancelled');
CREATE TABLE subscriptions (
  id                   uuid PRIMARY KEY,
  store_id             uuid NOT NULL UNIQUE REFERENCES stores (id),
  plan_id              uuid NOT NULL REFERENCES plans (id),
  status               subscription_status NOT NULL,
  current_period_start timestamptz NOT NULL,
  current_period_end   timestamptz NOT NULL,
  trial_ends_at        timestamptz,
  trial_reminders_sent integer NOT NULL DEFAULT 0, -- 1: 3-day notice, 2: 1-day notice, 3: ended
  cancel_at_period_end boolean NOT NULL DEFAULT false,
  billing_currency     char(3) NOT NULL DEFAULT 'USD',
  partner_referral_id  uuid REFERENCES partner_referrals (id),
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  version              integer NOT NULL DEFAULT 1
);
CREATE INDEX subscriptions_trial_idx ON subscriptions (trial_ends_at) WHERE status = 'trialing';
CREATE TRIGGER subscriptions_set_updated_at BEFORE UPDATE ON subscriptions FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Plans (prices are placeholders; the business sets final pricing).
INSERT INTO plans (id, key, name, interval, price_minor, features, limits, sort, visible_public) VALUES
 ('01a10000-0000-7000-8000-00000000000a', 'starter', 'Starter', 'month', 900,
  '{"custom_roles":false,"report_builder":false,"einvoicing":false}',
  '{"staff_seats":1,"locations":1,"locales":2,"markets":1,"files_gb":2,"api_rate_per_sec":2,"audit_retention_days":90,"concurrent_trials":3}', 10, true),
 ('01a10000-0000-7000-8000-00000000000b', 'basic', 'Basic', 'month', 1900,
  '{"custom_roles":false,"report_builder":false,"einvoicing":false}',
  '{"staff_seats":2,"locations":2,"locales":2,"markets":2,"files_gb":5,"api_rate_per_sec":2,"audit_retention_days":90,"concurrent_trials":3}', 20, true),
 ('01a10000-0000-7000-8000-00000000000c', 'grow', 'Grow', 'month', 4900,
  '{"custom_roles":true,"report_builder":false,"einvoicing":false}',
  '{"staff_seats":5,"locations":5,"locales":5,"markets":5,"files_gb":20,"api_rate_per_sec":4,"audit_retention_days":365,"concurrent_trials":3}', 30, true),
 ('01a10000-0000-7000-8000-00000000000d', 'advanced', 'Advanced', 'month', 14900,
  '{"custom_roles":true,"report_builder":true,"einvoicing":true}',
  '{"staff_seats":15,"locations":10,"locales":10,"markets":20,"files_gb":100,"api_rate_per_sec":10,"audit_retention_days":1095,"concurrent_trials":3}', 40, true),
 ('01a10000-0000-7000-8000-00000000000e', 'development', 'Development', 'month', 0,
  '{"custom_roles":true,"report_builder":true,"einvoicing":true,"accept_payments":false}',
  '{"staff_seats":15,"locations":10,"locales":10,"markets":20,"files_gb":5,"api_rate_per_sec":4,"audit_retention_days":90}', 90, false);

REVOKE ALL ON organizations, organization_members, organization_invitations, partner_profiles, merchant_profiles,
  signup_attribution, collaborator_requests, store_transfers, partner_referrals, partner_earnings, partner_payouts,
  subscriptions, user_store_visits FROM sooquna_app, sooquna_readonly;
-- Plans are public catalogue data.
GRANT SELECT ON plans TO sooquna_app, sooquna_readonly;
REVOKE INSERT, UPDATE, DELETE ON plans FROM sooquna_app;

-- +goose Down
DROP INDEX store_members_user_idx;
DROP TABLE user_store_visits;
DROP TABLE subscriptions;
DROP TYPE subscription_status;
DROP TABLE plans;
DROP TABLE partner_payouts;
DROP TABLE partner_earnings;
DROP TYPE earning_status;
DROP TABLE partner_referrals;
DROP TABLE store_transfers;
DROP TYPE transfer_status;
DROP TABLE collaborator_requests;
DROP TYPE collab_status;
ALTER TABLE stores DROP COLUMN created_by, DROP COLUMN is_development, DROP COLUMN org_id;
DROP TABLE signup_attribution;
DROP TABLE merchant_profiles;
DROP TABLE partner_profiles;
DROP TABLE organization_invitations;
DROP TABLE organization_members;
DROP TABLE organizations;
DROP TYPE org_role;
DROP TYPE partner_status;
DROP TYPE org_type;
ALTER TABLE users DROP COLUMN onboarded_at, DROP COLUMN phone, DROP COLUMN country;
