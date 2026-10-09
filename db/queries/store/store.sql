-- Store creation runs on the sooquna_platform pool (it creates the tenant).

-- name: HandleTaken :one
SELECT EXISTS (SELECT 1 FROM stores WHERE handle = $1);

-- name: InsertStore :one
INSERT INTO stores (id, handle, name, status, country, currency, timezone, primary_locale, enabled_locales,
                    org_id, is_development, created_by)
VALUES ($1, $2, $3, 'provisioning', $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetStore :one
SELECT * FROM stores WHERE id = $1;

-- name: SetStoreStatus :exec
UPDATE stores SET status = $2, version = version + 1 WHERE id = $1;

-- name: MarkStoreLaunched :exec
UPDATE stores SET launched_at = now(), version = version + 1 WHERE id = $1;

-- name: UpdateStoreDetails :one
UPDATE stores SET name = $2, timezone = $3, weight_unit = $4, unit_system = $5, version = version + 1
WHERE id = $1 AND version = $6
RETURNING *;

-- name: InsertDomainIndex :exec
INSERT INTO domains_index (hostname, store_id, is_primary) VALUES ($1, $2, $3) ON CONFLICT (hostname) DO NOTHING;

-- name: InsertOwnerMember :exec
INSERT INTO store_members (store_id, user_id, kind, accepted_at) VALUES ($1, $2, 'owner', now())
ON CONFLICT DO NOTHING;

-- name: InsertStoreSettings :exec
INSERT INTO store_settings (store_id, legal_name, contact_email, sender_email_name, brand, sells, industry)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (store_id) DO NOTHING;

-- name: InsertProvisioning :exec
INSERT INTO store_provisioning (store_id, params) VALUES ($1, $2) ON CONFLICT (store_id) DO NOTHING;

-- ---------- tenant (store context) ----------

-- name: GetStoreSettings :one
SELECT * FROM store_settings WHERE store_id = $1;

-- name: UpdateStoreSettings :one
UPDATE store_settings
SET legal_name = $2, tax_registration_no = $3, address = $4, contact_email = $5, sender_email_name = $6,
    support_phone = $7, order_prefix = $8, order_suffix = $9, brand = $10, version = version + 1
WHERE store_id = $1 AND version = $11
RETURNING *;

-- name: DismissSetupGuide :exec
UPDATE store_settings SET setup_guide_dismissed = $2, version = version + 1 WHERE store_id = $1;

-- name: SetPasswordProtected :exec
UPDATE store_settings SET password_protected = $2, version = version + 1 WHERE store_id = $1;

-- name: GetProvisioning :one
SELECT * FROM store_provisioning WHERE store_id = $1;

-- name: MarkStepDone :exec
UPDATE store_provisioning
SET steps = jsonb_set(steps, ARRAY[sqlc.arg('step')::text], jsonb_build_object('done_at', now()), true)
WHERE store_id = sqlc.arg('store_id');

-- name: MarkStepFailed :exec
UPDATE store_provisioning
SET steps = jsonb_set(steps, ARRAY[sqlc.arg('step')::text], jsonb_build_object('error', sqlc.arg('error')::text), true),
    failures = failures + 1
WHERE store_id = sqlc.arg('store_id');

-- name: FinishProvisioning :exec
UPDATE store_provisioning SET finished_at = now() WHERE store_id = $1 AND finished_at IS NULL;
