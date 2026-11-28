-- Back-in-stock alerts, V2 (specs-v2/49): each request has a status
-- (waiting → notified → converted, or cancelled when the shopper opts out),
-- alerts go out in batches sized to the stock that came back, and a click
-- or an order within 7 days is recorded.

-- +goose Up
ALTER TABLE stock_notifications
  ADD COLUMN status text NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'notified', 'converted', 'cancelled')),
  ADD COLUMN token_hash bytea,          -- the alert's links (shop, unsubscribe)
  ADD COLUMN clicked_at timestamptz,
  ADD COLUMN converted_order_id uuid,
  ADD COLUMN converted_at timestamptz,
  ADD COLUMN cancelled_at timestamptz;
UPDATE stock_notifications SET status = 'notified' WHERE notified_at IS NOT NULL;

DROP INDEX stock_notifications_pending_key;
DROP INDEX stock_notifications_variant_idx;
CREATE UNIQUE INDEX stock_notifications_pending_key ON stock_notifications (store_id, variant_id, contact_type, contact_value) WHERE status = 'waiting';
CREATE INDEX stock_notifications_waiting_idx ON stock_notifications (store_id, variant_id, created_at) WHERE status = 'waiting';
CREATE UNIQUE INDEX stock_notifications_token_idx ON stock_notifications (token_hash) WHERE token_hash IS NOT NULL;
CREATE INDEX stock_notifications_notified_idx ON stock_notifications (store_id, contact_value, notified_at) WHERE status = 'notified';

-- +goose Down
DROP INDEX stock_notifications_notified_idx;
DROP INDEX stock_notifications_token_idx;
DROP INDEX stock_notifications_waiting_idx;
DROP INDEX stock_notifications_pending_key;
DELETE FROM stock_notifications WHERE status = 'cancelled' AND notified_at IS NULL;
CREATE UNIQUE INDEX stock_notifications_pending_key ON stock_notifications (store_id, variant_id, contact_type, contact_value) WHERE notified_at IS NULL;
CREATE INDEX stock_notifications_variant_idx ON stock_notifications (store_id, variant_id) WHERE notified_at IS NULL;
ALTER TABLE stock_notifications DROP COLUMN cancelled_at, DROP COLUMN converted_at, DROP COLUMN converted_order_id,
  DROP COLUMN clicked_at, DROP COLUMN token_hash, DROP COLUMN status;
