-- name: EnsureTaxSettings :exec
INSERT INTO tax_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: GetTaxSettings :one
SELECT * FROM tax_settings WHERE store_id = $1;

-- name: UpdateTaxSettings :one
UPDATE tax_settings SET prices_include_tax = @prices_include_tax, charge_tax_on_shipping = @charge_tax_on_shipping,
  rounding = @rounding, display_mode = @display_mode, version = version + 1
WHERE store_id = @store_id AND version = @version
RETURNING *;

-- name: ListRegistrations :many
SELECT * FROM tax_registrations ORDER BY country;

-- name: GetRegistration :one
SELECT * FROM tax_registrations WHERE id = $1;

-- name: InsertRegistration :one
INSERT INTO tax_registrations (store_id, id, country, number, name_on_registration, effective_from, active)
VALUES (@store_id, @id, @country, @number, @name_on_registration, @effective_from, @active)
RETURNING *;

-- name: UpdateRegistration :one
UPDATE tax_registrations SET number = @number, name_on_registration = @name_on_registration, effective_from = @effective_from, active = @active
WHERE id = @id
RETURNING *;

-- name: DeleteRegistration :execrows
DELETE FROM tax_registrations WHERE id = $1;

-- name: ListOverrides :many
SELECT * FROM store_tax_overrides ORDER BY country, scope, region, created_at;

-- name: GetOverride :one
SELECT * FROM store_tax_overrides WHERE id = $1;

-- name: InsertOverride :one
INSERT INTO store_tax_overrides (store_id, id, scope, scope_id, country, region, rate, name)
VALUES (@store_id, @id, @scope, @scope_id, @country, @region, @rate::numeric, @name)
RETURNING *;

-- name: UpdateOverride :one
UPDATE store_tax_overrides SET region = @region, rate = @rate::numeric, name = @name WHERE id = @id
RETURNING *;

-- name: DeleteOverride :execrows
DELETE FROM store_tax_overrides WHERE id = $1;

-- name: RatesOn :many
-- Default rates in force on a date.
SELECT * FROM tax_rates
WHERE effective_from <= @day::date AND (effective_to IS NULL OR effective_to > @day::date)
ORDER BY country, region;

-- name: AllRates :many
SELECT * FROM tax_rates ORDER BY country, region, effective_from DESC;
