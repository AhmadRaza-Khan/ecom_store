-- Regional address fields at checkout (Settings > Checkout): per country, the
-- extra fields the merchant turns on and whether the address line stays
-- required, e.g. {"QA": {"zone": "required", "street": "required",
-- "building": "required", "address1": "optional"}}. The fields themselves
-- are listed in internal/platform/address (regional.go); empty means the
-- standard form only, as before.

-- +goose Up
ALTER TABLE checkout_settings ADD COLUMN address_fields jsonb NOT NULL DEFAULT '{}'
  CHECK (jsonb_typeof(address_fields) = 'object');

-- +goose Down
ALTER TABLE checkout_settings DROP COLUMN address_fields;
