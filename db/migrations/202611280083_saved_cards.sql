-- Saved cards (specs-v2/61 §2 and 52 §5, with SkipCash): when the
-- merchant's SkipCash account is set up for recurring payments (saved
-- cards), the card token SkipCash returns for a paid checkout is kept,
-- encrypted, on its payment attempt. A post-purchase offer or a
-- pre-order's balance is then paid on SkipCash's page with that card: the
-- buyer only confirms with their bank's code. One-time-payment accounts
-- keep no token and nothing here is used.

-- +goose Up
ALTER TABLE payment_attempts ADD COLUMN card_token_enc bytea;

-- A fifth payment owner: an accepted post-purchase offer, paid on the
-- provider's page.
ALTER TABLE payment_attempts ADD COLUMN offer_view_id uuid;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check
  CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL OR change_request_id IS NOT NULL OR balance_request_id IS NOT NULL
    OR offer_view_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts VALIDATE CONSTRAINT payment_attempts_owner_check;
CREATE INDEX payment_attempts_offer_view_idx ON payment_attempts (store_id, offer_view_id) WHERE offer_view_id IS NOT NULL;

-- The offer the buyer is paying for (the variant they chose), while they
-- confirm on the provider's page.
ALTER TABLE post_purchase_offer_views ADD COLUMN paying_variant_id uuid;
ALTER TABLE post_purchase_offer_views ADD COLUMN paying_at timestamptz;

-- +goose Down
ALTER TABLE post_purchase_offer_views DROP COLUMN paying_at;
ALTER TABLE post_purchase_offer_views DROP COLUMN paying_variant_id;
DROP INDEX payment_attempts_offer_view_idx;
ALTER TABLE payment_attempts DROP CONSTRAINT payment_attempts_owner_check;
DELETE FROM payment_attempts WHERE checkout_id IS NULL AND draft_order_id IS NULL AND change_request_id IS NULL AND balance_request_id IS NULL;
ALTER TABLE payment_attempts ADD CONSTRAINT payment_attempts_owner_check
  CHECK (checkout_id IS NOT NULL OR draft_order_id IS NOT NULL OR change_request_id IS NOT NULL OR balance_request_id IS NOT NULL) NOT VALID;
ALTER TABLE payment_attempts DROP COLUMN offer_view_id;
ALTER TABLE payment_attempts DROP COLUMN card_token_enc;
