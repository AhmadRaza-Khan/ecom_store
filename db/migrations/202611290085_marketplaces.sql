-- Marketplace connect (specs-v2/62): the merchant's own seller account on
-- a marketplace (Amazon .ae/.sa now; noon once its API is opened to us) is
-- connected to the store. One catalog and one stock pool: chosen variants
-- are listed there, stock and prices are pushed within a minute of a
-- change, and the marketplace's orders come in as store orders (source
-- marketplace_<channel>), fulfilled here and confirmed back with tracking.

-- +goose Up
CREATE TABLE channel_connections (
  store_id              uuid NOT NULL REFERENCES stores (id),
  id                    uuid NOT NULL,
  channel               text NOT NULL CHECK (channel IN ('amazon', 'noon')),
  name                  text NOT NULL DEFAULT '' CHECK (length(name) <= 100),
  credentials_encrypted bytea,
  credentials_hint      jsonb NOT NULL DEFAULT '{}',
  marketplace_ids       text[] NOT NULL DEFAULT '{}',
  -- price rule, exchange rates, stock buffer, fulfilment, invoicing, import switch
  settings              jsonb NOT NULL DEFAULT '{}',
  status                text NOT NULL DEFAULT 'connected' CHECK (status IN ('connected', 'error', 'paused', 'disconnected')),
  last_order_sync_at    timestamptz,
  last_stock_sync_at    timestamptz,
  last_error            text,
  error_notified_at     timestamptz,
  created_by            text NOT NULL DEFAULT '',
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  version               integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX channel_connections_one_idx ON channel_connections (store_id, channel) WHERE status <> 'disconnected';
CREATE TRIGGER channel_connections_set_updated_at BEFORE UPDATE ON channel_connections FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One row per variant and marketplace.
CREATE TABLE channel_listings (
  store_id         uuid NOT NULL,
  id               uuid NOT NULL,
  connection_id    uuid NOT NULL,
  marketplace_id   text NOT NULL,
  variant_id       uuid NOT NULL,
  external_id      text,  -- ASIN / noon SKU once known
  external_sku     text NOT NULL,  -- the seller SKU on the marketplace (our variant SKU)
  product_type     text,  -- the marketplace's product type for the listing
  status           text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'error', 'inactive')),
  errors           jsonb NOT NULL DEFAULT '[]',
  price_override   bigint CHECK (price_override >= 0),  -- marketplace currency, minor units
  pushed_price     bigint,
  pushed_quantity  integer,
  needs_create     boolean NOT NULL DEFAULT true,
  needs_push       boolean NOT NULL DEFAULT true,  -- stock or price changed since the last push
  removing         boolean NOT NULL DEFAULT false,
  last_pushed_at   timestamptz,
  last_checked_at  timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, connection_id, marketplace_id, variant_id),
  UNIQUE (store_id, connection_id, marketplace_id, external_sku),
  FOREIGN KEY (store_id, connection_id) REFERENCES channel_connections (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE
);
CREATE INDEX channel_listings_push_idx ON channel_listings (store_id, connection_id) WHERE needs_push OR needs_create OR removing;
CREATE INDEX channel_listings_variant_idx ON channel_listings (store_id, variant_id);
CREATE TRIGGER channel_listings_set_updated_at BEFORE UPDATE ON channel_listings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Our product category -> the marketplace's product type, with the
-- attributes every listing in it gets.
CREATE TABLE channel_category_mappings (
  store_id          uuid NOT NULL,
  connection_id     uuid NOT NULL,
  taxonomy_id       text NOT NULL,
  external_category text NOT NULL CHECK (length(external_category) BETWEEN 1 AND 200),
  attributes        jsonb NOT NULL DEFAULT '{}',
  updated_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, connection_id, taxonomy_id),
  FOREIGN KEY (store_id, connection_id) REFERENCES channel_connections (store_id, id) ON DELETE CASCADE
);

CREATE TABLE channel_orders (
  store_id           uuid NOT NULL,
  connection_id      uuid NOT NULL,
  external_order_id  text NOT NULL,
  marketplace_id     text NOT NULL DEFAULT '',
  order_id           uuid,
  raw                jsonb NOT NULL DEFAULT '{}',
  status             text NOT NULL DEFAULT 'imported' CHECK (status IN ('imported', 'shipped', 'cancelled', 'error', 'skipped')),
  fulfilled_by       text NOT NULL DEFAULT 'merchant' CHECK (fulfilled_by IN ('merchant', 'marketplace')),
  currency           text NOT NULL DEFAULT '',
  gross              bigint NOT NULL DEFAULT 0,  -- marketplace currency, minor units
  fees               bigint,                     -- marketplace fees, once settled
  items              jsonb NOT NULL DEFAULT '[]', -- [{order_item_id, line_id, sku, quantity}]
  shipments          jsonb NOT NULL DEFAULT '[]', -- [{fulfillment_id, at, tracking}]
  error              text,
  synced_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, connection_id, external_order_id),
  FOREIGN KEY (store_id, connection_id) REFERENCES channel_connections (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE SET NULL (order_id)
);
CREATE UNIQUE INDEX channel_orders_order_idx ON channel_orders (store_id, order_id) WHERE order_id IS NOT NULL;
CREATE INDEX channel_orders_fees_idx ON channel_orders (store_id, connection_id) WHERE fees IS NULL AND status = 'shipped';

-- Marketplace publications show on the product's channels.
ALTER TABLE publications DROP CONSTRAINT publications_channel_check;
ALTER TABLE publications ADD CONSTRAINT publications_channel_check
  CHECK (channel IN ('online_store', 'pos', 'google', 'meta') OR channel ~ '^marketplace_[a-z0-9_]{2,30}$') NOT VALID;
ALTER TABLE publications VALIDATE CONSTRAINT publications_channel_check;

ALTER TABLE channel_connections ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_connections FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON channel_connections
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE channel_listings ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_listings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON channel_listings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE channel_category_mappings ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_category_mappings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON channel_category_mappings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE channel_orders ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_orders FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON channel_orders
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Plans: marketplaces from Grow up (29).
UPDATE plans SET features = features || '{"marketplaces": true}' WHERE key IN ('grow', 'advanced', 'development');
UPDATE plans SET features = features || '{"marketplaces": false}' WHERE key IN ('starter', 'basic');

-- channels.manage goes to the roles that manage the store's settings.
UPDATE roles SET permissions = array_append(permissions, 'channels.manage')
  WHERE 'settings.general' = ANY (permissions) AND NOT 'channels.manage' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'channels.manage');
UPDATE plans SET features = features - 'marketplaces';
DELETE FROM publications WHERE channel LIKE 'marketplace\_%';
ALTER TABLE publications DROP CONSTRAINT publications_channel_check;
ALTER TABLE publications ADD CONSTRAINT publications_channel_check CHECK (channel IN ('online_store', 'pos', 'google', 'meta'));
DROP TABLE channel_orders;
DROP TABLE channel_category_mappings;
DROP TABLE channel_listings;
DROP TABLE channel_connections;
