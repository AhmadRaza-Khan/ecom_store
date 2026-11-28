-- Pre-orders and deposits (specs-v2/52): a sold-out variant sells as a
-- pre-order on a selling plan (category pre_order; the plans table is the
-- one subscriptions, 41, will extend), up to a maximum quantity. The buyer
-- pays in full, a deposit, or nothing now; the rest is a balance request,
-- collected when the stock arrives (or on a date). Pre-order lines wait in a
-- fulfillment order on hold until then.

-- +goose Up
CREATE TABLE selling_plans (
  store_id       uuid NOT NULL REFERENCES stores (id),
  id             uuid NOT NULL,
  name           text NOT NULL,
  category       text NOT NULL CHECK (category IN ('pre_order', 'subscription')),
  -- pre_order: what's paid at checkout
  deposit_type   text NOT NULL DEFAULT 'full' CHECK (deposit_type IN ('full', 'percentage', 'fixed', 'later')),
  deposit_value  bigint NOT NULL DEFAULT 0 CHECK (deposit_value >= 0), -- percent, or minor units per item
  -- and when the rest is asked for
  balance_due    text NOT NULL DEFAULT 'fulfillment' CHECK (balance_due IN ('fulfillment', 'date')),
  balance_due_at timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);

CREATE TABLE preorder_settings (
  store_id           uuid NOT NULL REFERENCES stores (id),
  variant_id         uuid NOT NULL,
  plan_id            uuid NOT NULL,
  enabled            boolean NOT NULL DEFAULT true,
  max_qty            integer CHECK (max_qty IS NULL OR max_qty > 0),
  sold_qty           integer NOT NULL DEFAULT 0 CHECK (sold_qty >= 0),
  expected_ship_date date,
  starts_at          timestamptz,
  ends_at            timestamptz,
  auto_switch        boolean NOT NULL DEFAULT true, -- back to normal sale once stock arrives
  updated_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, variant_id),
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, plan_id) REFERENCES selling_plans (store_id, id)
);

-- Pre-order quantity held while a checkout pays (like stock reservations).
CREATE TABLE preorder_holds (
  store_id    uuid NOT NULL REFERENCES stores (id),
  checkout_id uuid NOT NULL,
  variant_id  uuid NOT NULL,
  quantity    integer NOT NULL CHECK (quantity > 0),
  expires_at  timestamptz NOT NULL,
  PRIMARY KEY (store_id, checkout_id, variant_id)
);
CREATE INDEX preorder_holds_variant_idx ON preorder_holds (store_id, variant_id, expires_at);

-- The rest of a pre-order's price.
CREATE TABLE order_balance_requests (
  store_id                uuid NOT NULL REFERENCES stores (id),
  id                      uuid NOT NULL,
  order_id                uuid NOT NULL,
  amount                  bigint NOT NULL CHECK (amount > 0),
  currency                text NOT NULL,
  due_at                  timestamptz,           -- set when it's asked for (release, or the plan's date)
  status                  text NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'due', 'paid', 'cancelled')),
  payment_link_token_hash bytea,
  reminders_sent          integer NOT NULL DEFAULT 0,
  last_reminded_at        timestamptz,
  paid_at                 timestamptz,
  created_at              timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX order_balance_requests_order_idx ON order_balance_requests (store_id, order_id);
CREATE INDEX order_balance_requests_due_idx ON order_balance_requests (status, due_at) WHERE status IN ('waiting', 'due');

-- A variant sells as a pre-order now: on, in its window.
CREATE FUNCTION preorder_active(p_variant uuid) RETURNS boolean STABLE LANGUAGE sql AS $$
  SELECT coalesce((SELECT enabled AND (starts_at IS NULL OR starts_at <= now()) AND (ends_at IS NULL OR ends_at > now())
                   FROM preorder_settings WHERE variant_id = p_variant), false)
$$;

-- How many more can be pre-ordered: the maximum less what's sold and held
-- by checkouts paying now; NULL without a maximum.
CREATE FUNCTION preorder_remaining(p_variant uuid) RETURNS integer STABLE LANGUAGE sql AS $$
  SELECT CASE WHEN s.max_qty IS NULL THEN NULL ELSE greatest(s.max_qty - s.sold_qty
    - coalesce((SELECT sum(h.quantity) FROM preorder_holds h WHERE h.variant_id = s.variant_id AND h.expires_at > now()), 0), 0)::integer END
  FROM preorder_settings s WHERE s.variant_id = p_variant
$$;

-- A pre-order fulfillment order waits until this date (or the stock).
ALTER TABLE fulfillment_orders ADD COLUMN fulfill_at timestamptz;

-- cart_lines.selling_plan_id came with the V2 hooks; its plan now exists.
ALTER TABLE cart_lines ADD CONSTRAINT cart_lines_selling_plan_fk
  FOREIGN KEY (store_id, selling_plan_id) REFERENCES selling_plans (store_id, id) ON DELETE SET NULL (selling_plan_id) NOT VALID;
ALTER TABLE cart_lines VALIDATE CONSTRAINT cart_lines_selling_plan_fk;
CREATE INDEX order_lines_preorder_idx ON order_lines (store_id, variant_id) WHERE selling_plan IS NOT NULL;

-- A payment for a balance request.
ALTER TABLE payment_attempts ADD COLUMN balance_request_id uuid;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check
  CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL OR change_request_id IS NOT NULL OR balance_request_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts VALIDATE CONSTRAINT payment_attempts_owner_check;
CREATE INDEX payment_attempts_balance_idx ON payment_attempts (store_id, balance_request_id) WHERE balance_request_id IS NOT NULL;

ALTER TABLE selling_plans ENABLE ROW LEVEL SECURITY;
ALTER TABLE selling_plans FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON selling_plans
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE preorder_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE preorder_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON preorder_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE preorder_holds ENABLE ROW LEVEL SECURITY;
ALTER TABLE preorder_holds FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON preorder_holds
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE order_balance_requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_balance_requests FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON order_balance_requests
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP INDEX payment_attempts_balance_idx;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
DELETE FROM payment_attempts WHERE checkout_id IS NULL AND draft_order_id IS NULL AND change_request_id IS NULL;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check
  CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL OR change_request_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts DROP COLUMN balance_request_id;
DROP INDEX order_lines_preorder_idx;
ALTER TABLE cart_lines DROP CONSTRAINT cart_lines_selling_plan_fk;
ALTER TABLE fulfillment_orders DROP COLUMN fulfill_at;
DROP FUNCTION preorder_remaining(uuid);
DROP FUNCTION preorder_active(uuid);
DROP TABLE order_balance_requests;
DROP TABLE preorder_holds;
DROP TABLE preorder_settings;
DROP TABLE selling_plans;
