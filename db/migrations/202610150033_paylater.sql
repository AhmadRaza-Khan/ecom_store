-- +goose Up
-- PayLater (Qatar): pay in instalments (specs 12, phase 4).
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check
  CHECK (provider IN ('skipcash', 'sadad', 'myfatoorah', 'tap', 'paylater', 'tabby', 'tamara', 'cod', 'bank_transfer', 'manual'));

-- +goose Down
DELETE FROM payment_providers WHERE provider = 'paylater';
ALTER TABLE payment_providers DROP CONSTRAINT payment_providers_provider_check;
ALTER TABLE payment_providers ADD CONSTRAINT payment_providers_provider_check
  CHECK (provider IN ('skipcash', 'sadad', 'myfatoorah', 'tap', 'tabby', 'tamara', 'cod', 'bank_transfer', 'manual'));
