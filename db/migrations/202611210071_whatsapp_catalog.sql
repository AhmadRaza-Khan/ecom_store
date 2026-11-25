-- +goose Up
-- WhatsApp catalog (specs-v2/58 e): the store's products in its Meta
-- catalog, so they can be shared in chats; carts sent back become draft
-- orders with a payment link.

CREATE TABLE whatsapp_catalogs (
  store_id       uuid PRIMARY KEY REFERENCES stores (id),
  catalog_id     text NOT NULL CHECK (catalog_id ~ '^[0-9]{1,32}$'),
  locale         text NOT NULL DEFAULT 'en' CHECK (locale ~ '^[a-z]{2}$'),
  carts_to_drafts boolean NOT NULL DEFAULT true,  -- a cart sent in a chat becomes a draft order
  send_link      boolean NOT NULL DEFAULT false, -- and its payment link goes back at once (no shipping to add)
  status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'synced', 'error')),
  last_error     text NOT NULL DEFAULT '' CHECK (length(last_error) <= 1024),
  items          integer NOT NULL DEFAULT 0,
  last_synced_at timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1
);
CREATE TRIGGER whatsapp_catalogs_set_updated_at BEFORE UPDATE ON whatsapp_catalogs FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- What Meta has: a hash per item, so a sync sends only changes.
CREATE TABLE whatsapp_catalog_items (
  store_id    uuid NOT NULL REFERENCES stores (id),
  retailer_id text NOT NULL CHECK (length(retailer_id) <= 100),
  hash        bytea NOT NULL,
  synced_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, retailer_id)
);

ALTER TABLE whatsapp_catalogs ENABLE ROW LEVEL SECURITY;
ALTER TABLE whatsapp_catalogs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON whatsapp_catalogs
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE whatsapp_catalog_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE whatsapp_catalog_items FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON whatsapp_catalog_items
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- A draft made from a chat cart remembers the message, so a webhook
-- delivered twice makes one draft.
ALTER TABLE draft_orders ADD COLUMN source_message_id text CHECK (length(source_message_id) <= 255);
CREATE UNIQUE INDEX draft_orders_source_message_idx ON draft_orders (store_id, source_message_id) WHERE source_message_id IS NOT NULL;

-- +goose Down
DROP INDEX draft_orders_source_message_idx;
ALTER TABLE draft_orders DROP COLUMN source_message_id;
DROP TABLE whatsapp_catalog_items;
DROP TABLE whatsapp_catalogs;
