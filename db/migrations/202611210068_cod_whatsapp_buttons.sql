-- +goose Up
-- WhatsApp COD confirmation buttons (specs-v2/58 §2b): when the customer
-- tapped "Change address" (once per order: staff are told once).
ALTER TABLE orders ADD COLUMN cod_address_requested_at timestamptz;

-- +goose Down
ALTER TABLE orders DROP COLUMN cod_address_requested_at;
