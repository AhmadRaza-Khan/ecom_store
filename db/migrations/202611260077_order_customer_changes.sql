-- Customer self-service order changes (specs-v2/60): customers cancel or
-- change their own orders from the order status page and their account,
-- within the store's windows (Settings > Checkout > Order changes). Off
-- until the store turns it on.

-- +goose Up
CREATE TABLE order_change_settings (
  store_id              uuid PRIMARY KEY REFERENCES stores (id),
  enabled               boolean NOT NULL DEFAULT false,
  cancel_window_minutes integer NOT NULL DEFAULT 60 CHECK (cancel_window_minutes BETWEEN 0 AND 43200),
  edit_window_minutes   integer NOT NULL DEFAULT 60 CHECK (edit_window_minutes BETWEEN 0 AND 43200),
  -- quantity | remove | variant | address | contact
  allowed_edits         text[] NOT NULL DEFAULT '{quantity,remove,variant,address,contact}',
  -- cod | manual | card | pay_later | free
  payment_methods       text[] NOT NULL DEFAULT '{cod,manual,free}',
  exclude_tags          text[] NOT NULL DEFAULT '{}',
  require_reason        boolean NOT NULL DEFAULT true,
  notify_staff          boolean NOT NULL DEFAULT true,
  allow_store_credit    boolean NOT NULL DEFAULT false,
  version               integer NOT NULL DEFAULT 1,
  updated_at            timestamptz NOT NULL DEFAULT now()
);

-- What customers did (or tried: a change waiting for payment).
CREATE TABLE order_customer_requests (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  order_id      uuid NOT NULL,
  customer_id   uuid,
  kind          text NOT NULL CHECK (kind IN ('cancel', 'edit', 'address', 'contact')),
  status        text NOT NULL CHECK (status IN ('applied', 'pending_payment', 'payment_failed', 'rejected')),
  payload       jsonb NOT NULL DEFAULT '{}',
  reason        text NOT NULL DEFAULT '',
  note          text NOT NULL DEFAULT '',
  amount_due    bigint NOT NULL DEFAULT 0,   -- an edit that costs more: paid before it applies
  amount_refund bigint NOT NULL DEFAULT 0,
  currency      text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now(),
  applied_at    timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX order_customer_requests_order_idx ON order_customer_requests (store_id, order_id, created_at);
CREATE INDEX order_customer_requests_created_idx ON order_customer_requests (store_id, created_at);

-- Guest buyers prove it's them with a code sent to the order's email or
-- phone; the grant (a cookie) then lets them act on that order for 30 min.
CREATE TABLE order_action_challenges (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  order_id         uuid NOT NULL,
  code_hash        bytea NOT NULL,
  attempts         integer NOT NULL DEFAULT 0,
  expires_at       timestamptz NOT NULL,
  consumed_at      timestamptz,
  grant_hash       bytea,
  grant_expires_at timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX order_action_challenges_order_idx ON order_action_challenges (store_id, order_id, created_at DESC);

-- The window closes the moment staff start buying a label (or fulfil, or
-- hold the order): set before the courier is called.
ALTER TABLE orders ADD COLUMN customer_changes_closed_at timestamptz;

-- A payment for the difference an edit costs.
ALTER TABLE payment_attempts ADD COLUMN change_request_id uuid;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check
  CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL OR change_request_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts VALIDATE CONSTRAINT payment_attempts_owner_check;
CREATE INDEX payment_attempts_change_idx ON payment_attempts (store_id, change_request_id) WHERE change_request_id IS NOT NULL;

ALTER TABLE order_change_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_change_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON order_change_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE order_customer_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_customer_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON order_customer_requests
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE order_action_challenges ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_action_challenges FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON order_action_challenges
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE order_action_challenges;
DROP TABLE order_customer_requests;
DROP TABLE order_change_settings;
DROP INDEX payment_attempts_change_idx;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
DELETE FROM payment_attempts WHERE checkout_id IS NULL AND draft_order_id IS NULL;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts DROP COLUMN change_request_id;
ALTER TABLE orders DROP COLUMN customer_changes_closed_at;
