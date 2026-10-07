-- name: InsertDiscount :one
INSERT INTO discounts (store_id, id, title, method, type, value_type, value, applies_to, prerequisites, shipping, customer_eligibility,
  min_requirement, combines_with, usage_limit, once_per_customer, starts_at, ends_at, created_by)
VALUES (@store_id, @id, @title, @method, @type, @value_type, @value, @applies_to, @prerequisites, @shipping, @customer_eligibility,
  @min_requirement, @combines_with, @usage_limit, @once_per_customer, @starts_at, @ends_at, @created_by)
RETURNING *;

-- name: UpdateDiscount :one
UPDATE discounts SET title = @title, value_type = @value_type, value = @value, applies_to = @applies_to, prerequisites = @prerequisites,
  shipping = @shipping, customer_eligibility = @customer_eligibility, min_requirement = @min_requirement, combines_with = @combines_with,
  usage_limit = @usage_limit, once_per_customer = @once_per_customer, starts_at = @starts_at, ends_at = @ends_at, version = version + 1
WHERE id = @id AND version = @version
RETURNING *;

-- name: GetDiscount :one
SELECT * FROM discounts WHERE id = $1;

-- name: GetDiscountForUpdate :one
SELECT * FROM discounts WHERE id = $1 FOR UPDATE;

-- name: SetDiscountDates :one
UPDATE discounts SET starts_at = @starts_at, ends_at = @ends_at, version = version + 1 WHERE id = @id RETURNING *;

-- name: DeleteDiscount :execrows
DELETE FROM discounts WHERE id = $1;

-- name: ActiveAutomatic :many
SELECT * FROM discounts
WHERE method = 'automatic' AND starts_at <= @at AND (ends_at IS NULL OR ends_at > @at);

-- name: CodeSummaries :many
-- First code and number of codes per discount (index page).
SELECT discount_id, min(code)::text AS first_code, count(*) AS codes
FROM discount_codes WHERE discount_id = ANY(@ids::uuid[]) GROUP BY discount_id;

-- ---------- codes ----------

-- name: InsertCode :one
INSERT INTO discount_codes (store_id, id, discount_id, code) VALUES (@store_id, @id, @discount_id, @code)
RETURNING *;

-- name: InsertCodes :execrows
INSERT INTO discount_codes (store_id, id, discount_id, code)
SELECT @store_id, gen_random_uuid(), @discount_id, c FROM unnest(@codes::text[]) AS c
ON CONFLICT DO NOTHING;

-- name: ListCodes :many
SELECT * FROM discount_codes
WHERE discount_id = @discount_id AND (@q::text = '' OR code ILIKE '%' || @q || '%')
ORDER BY created_at, code LIMIT @lim OFFSET @off;

-- name: CountCodes :one
SELECT count(*) FROM discount_codes WHERE discount_id = $1;

-- name: AllCodes :many
SELECT code::text, usage_count, created_at FROM discount_codes WHERE discount_id = $1 ORDER BY created_at, code;

-- name: GetCode :one
SELECT * FROM discount_codes WHERE code = $1;

-- name: UpdateCode :one
UPDATE discount_codes SET code = @code WHERE id = @id AND discount_id = @discount_id RETURNING *;

-- name: DeleteCode :execrows
DELETE FROM discount_codes WHERE id = @id AND discount_id = @discount_id;

-- ---------- redemptions ----------

-- name: UseDiscount :one
-- Counts a use only while under the limit: concurrent checkouts can't overshoot (specs 16 §3).
UPDATE discounts SET usage_count = usage_count + 1
WHERE id = $1 AND (usage_limit IS NULL OR usage_count < usage_limit)
RETURNING usage_count;

-- name: UseCode :exec
UPDATE discount_codes SET usage_count = usage_count + 1 WHERE id = $1;

-- name: CustomerRedeemed :one
SELECT EXISTS (SELECT 1 FROM discount_redemptions
  WHERE discount_id = @discount_id AND ((sqlc.narg('customer_id')::uuid IS NOT NULL AND customer_id = sqlc.narg('customer_id'))
    OR (sqlc.narg('email')::text IS NOT NULL AND email = sqlc.narg('email')::citext)
    OR (sqlc.narg('phone')::text IS NOT NULL AND phone = sqlc.narg('phone'))))::boolean;

-- name: InsertRedemption :exec
INSERT INTO discount_redemptions (store_id, id, discount_id, code_id, order_id, customer_id, email, phone, amount, currency)
VALUES (@store_id, @id, @discount_id, @code_id, @order_id, @customer_id, @email, @phone, @amount, @currency);

-- name: ListRedemptions :many
SELECT * FROM discount_redemptions WHERE discount_id = $1 ORDER BY created_at DESC LIMIT 200;
