-- +goose Up
-- More payment providers (specs 12, phase 4): Sadad, MyFatoorah and Tap for
-- cards, Tabby and Tamara to pay later, and bank transfer and a custom
-- manual method beside cash on delivery.
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check
  CHECK (provider IN ('skipcash', 'sadad', 'myfatoorah', 'tap', 'tabby', 'tamara', 'cod', 'bank_transfer', 'manual'));

-- +goose Down
DELETE FROM payment_providers WHERE provider NOT IN ('skipcash', 'cod');
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check CHECK (provider IN ('skipcash', 'cod'));
