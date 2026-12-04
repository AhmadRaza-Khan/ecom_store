-- +goose Up
-- QNB (Qatar): card payments on QNB's Hosted Checkout (the Mastercard
-- Gateway), specs 12 §2.
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check
  CHECK (provider IN ('skipcash', 'qnb', 'sadad', 'myfatoorah', 'tap', 'paylater', 'tabby', 'tamara', 'cod', 'bank_transfer', 'manual'));

-- +goose Down
DELETE FROM payment_providers WHERE provider = 'qnb';
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check
  CHECK (provider IN ('skipcash', 'sadad', 'myfatoorah', 'tap', 'paylater', 'tabby', 'tamara', 'cod', 'bank_transfer', 'manual'));
