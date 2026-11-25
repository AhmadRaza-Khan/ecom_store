-- +goose Up
-- Orders from WhatsApp conversations (specs-v2/58 f, 26): an order placed
-- by someone who wrote to the store on WhatsApp in the 7 days before is
-- attributed to that conversation (last touch). Reports count it under the
-- WhatsApp channel unless a campaign brought the visit.

ALTER TABLE orders ADD COLUMN conversation_id uuid;
CREATE INDEX orders_conversation_idx ON orders (store_id, conversation_id) WHERE conversation_id IS NOT NULL;

-- +goose Down
DROP INDEX orders_conversation_idx;
ALTER TABLE orders DROP COLUMN conversation_id;
