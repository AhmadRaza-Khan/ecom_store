-- Post-purchase offers (specs-v2/61): after the order is placed and before
-- the thank-you page, one offer ("Add X for 20% off"), and a second one if
-- the buyer says no. Accepting adds the item to the same order: cash on
-- delivery and manual orders simply cost more, card orders are charged the
-- difference where the gateway can charge the same card again.

-- +goose Up
CREATE TABLE post_purchase_offers (
  store_id          uuid NOT NULL REFERENCES stores (id),
  id                uuid NOT NULL,
  name              text NOT NULL,
  status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused')),
  -- [{product_id, variant_ids (empty: any), quantity}]: one item for now
  items             jsonb NOT NULL DEFAULT '[]',
  -- {type: percentage | fixed_amount | none, value}: percent, or minor units off each item
  discount          jsonb NOT NULL DEFAULT '{}',
  -- {product_ids, collection_ids, segment_ids, countries, min_subtotal, max_subtotal}
  conditions        jsonb NOT NULL DEFAULT '{}',
  message           text NOT NULL DEFAULT '',
  priority          integer NOT NULL DEFAULT 0,
  -- Offers sharing a group split the orders between them (A/B).
  ab_group          text NOT NULL DEFAULT '',
  downsell_offer_id uuid,
  starts_at         timestamptz,
  ends_at           timestamptz,
  version           integer NOT NULL DEFAULT 1,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX post_purchase_offers_status_idx ON post_purchase_offers (store_id, status, priority DESC);

-- Every time an offer was shown, and what came of it (open while result is null).
CREATE TABLE post_purchase_offer_views (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  offer_id     uuid NOT NULL,
  order_id     uuid NOT NULL,
  downsell     boolean NOT NULL DEFAULT false,
  shown_at     timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  result       text CHECK (result IN ('accepted', 'declined', 'expired', 'payment_failed', 'unavailable')),
  resolved_at  timestamptz,
  variant_id   uuid,
  line_id      uuid, -- the order line it added
  amount_added bigint NOT NULL DEFAULT 0,
  currency     text NOT NULL,
  charge_ref   text,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX post_purchase_offer_views_open_idx ON post_purchase_offer_views (store_id, order_id) WHERE result IS NULL;
CREATE INDEX post_purchase_offer_views_order_idx ON post_purchase_offer_views (store_id, order_id, shown_at);
CREATE INDEX post_purchase_offer_views_offer_idx ON post_purchase_offer_views (store_id, offer_id, shown_at);
CREATE INDEX post_purchase_offer_views_shown_idx ON post_purchase_offer_views (store_id, shown_at);

-- The order confirmation (and COD confirmation, invoice) waits for the
-- offer until this time at most.
ALTER TABLE orders ADD COLUMN receipt_held_until timestamptz;

ALTER TABLE post_purchase_offers ENABLE ROW LEVEL SECURITY;
ALTER TABLE post_purchase_offers FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON post_purchase_offers
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE post_purchase_offer_views ENABLE ROW LEVEL SECURITY;
ALTER TABLE post_purchase_offer_views FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON post_purchase_offer_views
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE post_purchase_offer_views;
DROP TABLE post_purchase_offers;
ALTER TABLE orders DROP COLUMN receipt_held_until;
