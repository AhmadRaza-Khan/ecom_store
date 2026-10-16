-- Back-in-stock alerts (specs 39 "back_in_stock", 27 §7): customers ask
-- to be told when a sold-out variant returns; sent once when it does.

-- +goose Up
CREATE TABLE stock_notifications (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  product_id    uuid NOT NULL,
  variant_id    uuid NOT NULL,
  contact_type  text NOT NULL CHECK (contact_type IN ('email', 'whatsapp')),
  contact_value text NOT NULL CHECK (length(contact_value) BETWEEN 3 AND 254),
  locale        text NOT NULL DEFAULT 'en',
  customer_id   uuid,
  marketing     boolean NOT NULL DEFAULT false, -- also subscribed to news
  created_at    timestamptz NOT NULL DEFAULT now(),
  notified_at   timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX stock_notifications_pending_key ON stock_notifications (store_id, variant_id, contact_type, contact_value) WHERE notified_at IS NULL;
CREATE INDEX stock_notifications_variant_idx ON stock_notifications (store_id, variant_id) WHERE notified_at IS NULL;
CREATE INDEX stock_notifications_product_idx ON stock_notifications (store_id, product_id, created_at DESC);
ALTER TABLE stock_notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE stock_notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON stock_notifications
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE stock_notifications;
