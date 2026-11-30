-- Loyalty and referrals (specs-v2/50): points earned on orders (pending
-- until the order can no longer be returned), rewards redeemed as
-- single-use discount codes bound to the customer, tiers, expiry, and
-- referrals with fraud checks.

-- +goose Up
CREATE TABLE loyalty_programs (
  store_id   uuid PRIMARY KEY REFERENCES stores (id),
  enabled    boolean NOT NULL DEFAULT false,
  name       text NOT NULL DEFAULT '' CHECK (length(name) <= 60), -- "Rewards"; the points' name lives in earn_rules
  earn_rules jsonb NOT NULL DEFAULT '{}',
  rewards    jsonb NOT NULL DEFAULT '[]',
  tiers      jsonb NOT NULL DEFAULT '[]',
  expiry     jsonb NOT NULL DEFAULT '{}',
  referral   jsonb NOT NULL DEFAULT '{}',
  launcher   jsonb NOT NULL DEFAULT '{}',
  version    integer NOT NULL DEFAULT 1,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER loyalty_programs_set_updated_at BEFORE UPDATE ON loyalty_programs FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE loyalty_accounts (
  store_id          uuid NOT NULL REFERENCES stores (id),
  customer_id       uuid NOT NULL,
  points_available  bigint NOT NULL DEFAULT 0,
  points_pending    bigint NOT NULL DEFAULT 0,
  lifetime_points   bigint NOT NULL DEFAULT 0,
  tier              text NOT NULL DEFAULT '',
  tier_since        timestamptz,
  tier_expires_at   timestamptz,
  referral_code     text NOT NULL CHECK (referral_code ~ '^[A-Z0-9]{6,12}$'),
  joined_at         timestamptz,           -- signed in and joined (the sign-up bonus)
  last_activity_at  timestamptz NOT NULL DEFAULT now(),
  expiry_warned_at  timestamptz,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, customer_id),
  UNIQUE (store_id, referral_code),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id) ON DELETE CASCADE
);
CREATE INDEX loyalty_accounts_activity_idx ON loyalty_accounts (store_id, last_activity_at) WHERE points_available > 0;
CREATE TRIGGER loyalty_accounts_set_updated_at BEFORE UPDATE ON loyalty_accounts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The ledger: every change of a balance. bucket says which balance a row
-- changes (a release moves points from pending to available in two rows);
-- the sums per bucket equal the account (checked nightly).
CREATE TABLE loyalty_transactions (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  customer_id  uuid NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('earn', 'pending', 'release', 'redeem', 'reverse', 'expire', 'adjust')),
  bucket       text NOT NULL CHECK (bucket IN ('available', 'pending')),
  points       bigint NOT NULL,
  source       text NOT NULL DEFAULT '',   -- order | signup | birthday | first_order | review | social | referral | manual | reward
  source_key   text,                       -- makes a grant happen once ("order:<id>", "birthday:2026")
  order_id     uuid,
  reward_id    text,
  reward_code  text,
  referral_id  uuid,
  note         text NOT NULL DEFAULT '' CHECK (length(note) <= 500),
  actor        text NOT NULL DEFAULT '',
  available_at timestamptz,                -- pending rows: when they become available (NULL: waits for fulfilment)
  released     boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, customer_id) REFERENCES loyalty_accounts (store_id, customer_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX loyalty_transactions_once_idx ON loyalty_transactions (store_id, customer_id, source_key, kind, bucket) WHERE source_key IS NOT NULL;
CREATE INDEX loyalty_transactions_customer_idx ON loyalty_transactions (store_id, customer_id, created_at DESC);
CREATE INDEX loyalty_transactions_order_idx ON loyalty_transactions (store_id, order_id) WHERE order_id IS NOT NULL;
CREATE INDEX loyalty_transactions_due_idx ON loyalty_transactions (available_at) WHERE kind = 'pending' AND NOT released;

CREATE TABLE referrals (
  store_id             uuid NOT NULL REFERENCES stores (id),
  id                   uuid NOT NULL,
  referrer_customer_id uuid NOT NULL,
  referee_customer_id  uuid,
  referee_email        citext,
  referee_order_id     uuid,
  friend_code          text,
  status               text NOT NULL DEFAULT 'invited'
    CHECK (status IN ('invited', 'ordered', 'rewarded', 'flagged', 'rejected', 'cancelled')),
  fraud_flags          jsonb NOT NULL DEFAULT '[]',
  ip                   inet,
  reward_points        bigint NOT NULL DEFAULT 0,
  reward_issued_at     timestamptz,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, referrer_customer_id) REFERENCES loyalty_accounts (store_id, customer_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX referrals_referee_idx ON referrals (store_id, referee_customer_id) WHERE referee_customer_id IS NOT NULL;
CREATE INDEX referrals_referrer_idx ON referrals (store_id, referrer_customer_id, created_at DESC);
CREATE TRIGGER referrals_set_updated_at BEFORE UPDATE ON referrals FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Reward codes belong to one customer (16): only they can use them.
ALTER TABLE discount_codes ADD COLUMN customer_id uuid;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['loyalty_programs', 'loyalty_accounts', 'loyalty_transactions', 'referrals']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE discount_codes DROP COLUMN customer_id;
DROP TABLE referrals;
DROP TABLE loyalty_transactions;
DROP TABLE loyalty_accounts;
DROP TABLE loyalty_programs;
