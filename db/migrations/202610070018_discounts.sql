-- Discounts (specs 16 §1-3, §6), modelled on Shopify: four types (amount off
-- products, amount off order, buy X get Y, free shipping), applied by code or
-- automatically, with requirements, eligibility, limits and combinations.
-- Gift cards and store credit come with checkout/payments (11/12).

-- +goose Up
CREATE TYPE discount_method AS ENUM ('code', 'automatic');
CREATE TYPE discount_type AS ENUM ('product', 'order', 'bxgy', 'shipping');

CREATE TABLE discounts (
  store_id             uuid NOT NULL REFERENCES stores (id),
  id                   uuid NOT NULL,
  title                text NOT NULL CHECK (length(title) BETWEEN 1 AND 255), -- automatic: shown at checkout; code: internal
  method               discount_method NOT NULL,
  type                 discount_type NOT NULL,
  value_type           text NOT NULL DEFAULT 'percentage' CHECK (value_type IN ('percentage', 'fixed_amount', 'free')),
  value                bigint NOT NULL DEFAULT 0 CHECK (value >= 0), -- percentage: hundredths of a percent (1050 = 10.5%); fixed: minor units
  applies_to           jsonb NOT NULL DEFAULT '{"all": true}',       -- {all, product_ids, variant_ids, collection_ids, once_per_order, exclude_sale_items}
  prerequisites        jsonb NOT NULL DEFAULT '{}',                  -- bxgy: {buy: {...}, get: {...}, max_uses_per_order}
  shipping             jsonb NOT NULL DEFAULT '{}',                  -- free shipping: {countries: [] = all, max_rate}
  customer_eligibility jsonb NOT NULL DEFAULT '{"all": true}',       -- {all, segment_ids, customer_ids}
  min_requirement      jsonb NOT NULL DEFAULT '{"type": "none"}',    -- {type: none|amount|quantity, amount, quantity}
  combines_with        jsonb NOT NULL DEFAULT '{"product": false, "order": false, "shipping": false}',
  usage_limit          integer CHECK (usage_limit > 0),               -- total uses across all codes; NULL = unlimited
  once_per_customer    boolean NOT NULL DEFAULT false,
  starts_at            timestamptz NOT NULL DEFAULT now(),
  ends_at              timestamptz,
  usage_count          integer NOT NULL DEFAULT 0 CHECK (usage_count >= 0),
  created_by           text NOT NULL DEFAULT '',
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  version              integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  CHECK (ends_at IS NULL OR ends_at > starts_at),
  CHECK (usage_limit IS NULL OR usage_count <= usage_limit)
);
CREATE INDEX discounts_list_idx ON discounts (store_id, created_at DESC, id);
CREATE INDEX discounts_automatic_idx ON discounts (store_id, starts_at) WHERE method = 'automatic';
CREATE TRIGGER discounts_set_updated_at BEFORE UPDATE ON discounts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE discount_codes (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  discount_id uuid NOT NULL,
  code        citext NOT NULL CHECK (length(code) BETWEEN 1 AND 255 AND code::text !~ '\s'),
  usage_count integer NOT NULL DEFAULT 0 CHECK (usage_count >= 0),
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, code),
  FOREIGN KEY (store_id, discount_id) REFERENCES discounts (store_id, id) ON DELETE CASCADE
);
CREATE INDEX discount_codes_discount_idx ON discount_codes (store_id, discount_id, created_at);

-- One row per order that used a discount (written by orders, module 13).
CREATE TABLE discount_redemptions (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  discount_id uuid NOT NULL,
  code_id     uuid,
  order_id    uuid NOT NULL,
  customer_id uuid,
  email       citext,
  phone       text,
  amount      bigint NOT NULL CHECK (amount >= 0),
  currency    text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, discount_id, order_id),
  FOREIGN KEY (store_id, discount_id) REFERENCES discounts (store_id, id) ON DELETE CASCADE
);
CREATE INDEX discount_redemptions_customer_idx ON discount_redemptions (store_id, discount_id, customer_id);
CREATE INDEX discount_redemptions_email_idx ON discount_redemptions (store_id, discount_id, email);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['discounts', 'discount_codes', 'discount_redemptions']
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
DROP TABLE discount_redemptions;
DROP TABLE discount_codes;
DROP TABLE discounts;
DROP TYPE discount_type;
DROP TYPE discount_method;
