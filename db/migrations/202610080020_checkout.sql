-- Cart & checkout (specs 11). The cart lives on the store domain (cookie
-- "cart"); checkout is a one-page flow at /checkouts/{token} that snapshots
-- the cart's lines and re-prices them on every change and at payment.
-- Payments (12) and order creation (13) plug into checkout completion.

-- +goose Up
CREATE TABLE carts (
  store_id       uuid NOT NULL REFERENCES stores (id),
  id             uuid NOT NULL,
  token          text NOT NULL,                 -- opaque, in the "cart" cookie
  customer_id    uuid,
  currency       text NOT NULL,
  locale         text NOT NULL DEFAULT 'en',
  note           text NOT NULL DEFAULT '' CHECK (length(note) <= 5000),
  attributes     jsonb NOT NULL DEFAULT '{}',   -- cart attributes (gift message, …)
  discount_codes text[] NOT NULL DEFAULT '{}',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL DEFAULT now() + interval '14 days',
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, token)
);
CREATE INDEX carts_customer_idx ON carts (store_id, customer_id, updated_at DESC) WHERE customer_id IS NOT NULL;
CREATE INDEX carts_expiry_idx ON carts (expires_at);
CREATE TRIGGER carts_set_updated_at BEFORE UPDATE ON carts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE cart_lines (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  cart_id    uuid NOT NULL,
  line_key   text NOT NULL,                     -- variant id + properties hash (Shopify "key")
  variant_id uuid NOT NULL,
  quantity   integer NOT NULL CHECK (quantity BETWEEN 1 AND 9999),
  properties jsonb NOT NULL DEFAULT '{}',       -- line item properties (engraving text, …)
  position   integer NOT NULL DEFAULT 0,
  added_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, cart_id, line_key),
  FOREIGN KEY (store_id, cart_id) REFERENCES carts (store_id, id) ON DELETE CASCADE
);
CREATE INDEX cart_lines_cart_idx ON cart_lines (store_id, cart_id, position);

CREATE TABLE checkout_settings (
  store_id             uuid PRIMARY KEY REFERENCES stores (id),
  contact_method       text NOT NULL DEFAULT 'email' CHECK (contact_method IN ('email', 'phone', 'email_or_phone')),
  require_login        boolean NOT NULL DEFAULT false,
  company_field        text NOT NULL DEFAULT 'hidden' CHECK (company_field IN ('hidden', 'optional', 'required')),
  address2_field       text NOT NULL DEFAULT 'optional' CHECK (address2_field IN ('hidden', 'optional', 'required')),
  shipping_phone_field text NOT NULL DEFAULT 'optional' CHECK (shipping_phone_field IN ('hidden', 'optional', 'required')),
  first_name_field     text NOT NULL DEFAULT 'optional' CHECK (first_name_field IN ('optional', 'required')),
  email_marketing      text NOT NULL DEFAULT 'unchecked' CHECK (email_marketing IN ('hidden', 'unchecked', 'checked')),
  sms_marketing        text NOT NULL DEFAULT 'hidden' CHECK (sms_marketing IN ('hidden', 'unchecked', 'checked')),
  tipping_enabled      boolean NOT NULL DEFAULT false,
  tip_presets          integer[] NOT NULL DEFAULT '{5,10,15}', -- percent of subtotal
  terms_checkbox       boolean NOT NULL DEFAULT false,
  billing_same_default boolean NOT NULL DEFAULT true,
  order_notes          boolean NOT NULL DEFAULT false,         -- show a note field at checkout
  logo_asset_id        uuid,
  accent_color         text NOT NULL DEFAULT '#171717' CHECK (accent_color ~ '^#[0-9a-fA-F]{6}$'),
  button_radius        integer NOT NULL DEFAULT 6 CHECK (button_radius BETWEEN 0 AND 24),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  version              integer NOT NULL DEFAULT 1
);
CREATE TRIGGER checkout_settings_set_updated_at BEFORE UPDATE ON checkout_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE checkout_status AS ENUM ('open', 'processing', 'completed', 'expired');
CREATE TABLE checkouts (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  token              text NOT NULL,
  cart_id            uuid,
  customer_id        uuid,
  status             checkout_status NOT NULL DEFAULT 'open',
  currency           text NOT NULL,
  locale             text NOT NULL DEFAULT 'en',
  email              text,
  phone              text,
  marketing_email    boolean NOT NULL DEFAULT false,
  marketing_sms      boolean NOT NULL DEFAULT false,
  delivery_method    text NOT NULL DEFAULT 'shipping' CHECK (delivery_method IN ('shipping', 'pickup')),
  shipping_address   jsonb,
  billing_same       boolean NOT NULL DEFAULT true,
  billing_address    jsonb,
  shipping_handle    text,                    -- the chosen option (14); verified at payment
  shipping_line      jsonb,                   -- its title/price/kind/location as last offered
  delivery_slot      jsonb,                   -- local delivery: {date, key}
  pickup_location_id uuid,
  discount_codes     text[] NOT NULL DEFAULT '{}',
  line_items         jsonb NOT NULL DEFAULT '[]', -- [{variant_id, quantity, properties}]
  pricing            jsonb,                   -- the breakdown last shown (what the buyer agreed to)
  subtotal           bigint NOT NULL DEFAULT 0,
  discount_total     bigint NOT NULL DEFAULT 0,
  shipping_total     bigint NOT NULL DEFAULT 0,
  tax_total          bigint NOT NULL DEFAULT 0,
  tip                bigint NOT NULL DEFAULT 0 CHECK (tip >= 0),
  total              bigint NOT NULL DEFAULT 0,
  note               text NOT NULL DEFAULT '',
  attributes         jsonb NOT NULL DEFAULT '{}',
  payment_method     text,
  ip                 inet,
  user_agent         text NOT NULL DEFAULT '',
  last_activity_at   timestamptz NOT NULL DEFAULT now(),
  abandoned_at       timestamptz,             -- open, with contact, no activity for 1h
  recovered_at       timestamptz,
  completed_at       timestamptz,
  completed_order_id uuid,
  version            integer NOT NULL DEFAULT 1,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  expires_at         timestamptz NOT NULL DEFAULT now() + interval '30 days',
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, token),
  -- An order is created at most once per checkout (13): double clicks and
  -- duplicate gateway callbacks find it here.
  UNIQUE (store_id, completed_order_id)
);
CREATE INDEX checkouts_abandoned_idx ON checkouts (store_id, abandoned_at DESC) WHERE abandoned_at IS NOT NULL;
CREATE INDEX checkouts_activity_idx ON checkouts (last_activity_at) WHERE status = 'open' AND abandoned_at IS NULL;
CREATE INDEX checkouts_cart_idx ON checkouts (store_id, cart_id) WHERE status = 'open';
CREATE TRIGGER checkouts_set_updated_at BEFORE UPDATE ON checkouts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['carts', 'cart_lines', 'checkout_settings', 'checkouts']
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
DROP TABLE checkouts;
DROP TYPE checkout_status;
DROP TABLE checkout_settings;
DROP TABLE cart_lines;
DROP TABLE carts;
