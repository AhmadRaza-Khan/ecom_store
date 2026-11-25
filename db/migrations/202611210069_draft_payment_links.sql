-- +goose Up
-- Payment links for draft orders (specs 13 §4 "send invoice", specs-v2/58
-- payment link): the buyer pays a draft online from /invoices/<token>.

ALTER TABLE draft_orders ADD COLUMN invoice_token text CHECK (invoice_token IS NULL OR invoice_token ~ '^inv_[A-Za-z0-9_-]{20,64}$');
ALTER TABLE draft_orders ADD COLUMN invoice_sent_at timestamptz;
CREATE UNIQUE INDEX draft_orders_invoice_token_idx ON draft_orders (store_id, invoice_token) WHERE invoice_token IS NOT NULL;

-- A payment attempt belongs to a checkout, or to a draft paid from its link.
ALTER TABLE payment_attempts ADD COLUMN draft_order_id uuid;
ALTER TABLE payment_attempts ALTER COLUMN checkout_id DROP NOT NULL;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts VALIDATE CONSTRAINT payment_attempts_owner_check;
CREATE INDEX payment_attempts_draft_idx ON payment_attempts (store_id, draft_order_id, created_at DESC) WHERE draft_order_id IS NOT NULL;

-- +goose Down
DROP INDEX payment_attempts_draft_idx;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
DELETE FROM payment_attempts WHERE checkout_id IS NULL;
ALTER TABLE payment_attempts ALTER COLUMN checkout_id SET NOT NULL;
ALTER TABLE payment_attempts DROP COLUMN draft_order_id;
DROP INDEX draft_orders_invoice_token_idx;
ALTER TABLE draft_orders DROP COLUMN invoice_sent_at;
ALTER TABLE draft_orders DROP COLUMN invoice_token;
