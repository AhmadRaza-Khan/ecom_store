-- Locations use the shared country address format (internal/platform/address):
-- Qatar zone/street/building, KSA national address, ... like customer addresses.

-- +goose Up
UPDATE locations SET address = jsonb_build_object(
  'address1', coalesce(address->>'address1', ''), 'address2', coalesce(address->>'address2', ''),
  'city', coalesce(address->>'city', ''), 'province_code', coalesce(address->>'region', ''),
  'zip', coalesce(address->>'postal_code', ''), 'country_code', upper(coalesce(address->>'country', '')),
  'extra', '{}'::jsonb);

-- +goose Down
UPDATE locations SET address = jsonb_build_object(
  'address1', coalesce(address->>'address1', ''), 'address2', coalesce(address->>'address2', ''),
  'city', coalesce(address->>'city', ''), 'region', coalesce(address->>'province_code', ''),
  'postal_code', coalesce(address->>'zip', ''), 'country', coalesce(address->>'country_code', ''));
