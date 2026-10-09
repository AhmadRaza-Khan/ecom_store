-- Organizations & partners (sooquna_platform pool). Queries touching tenant
-- tables (store_members) filter by store_id explicitly: this role bypasses RLS.

-- name: CreateOrg :one
INSERT INTO organizations (id, type, name, country, billing_email, referral_code, partner_status)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: AddOrgMember :exec
INSERT INTO organization_members (org_id, user_id, role) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: GetOrg :one
SELECT * FROM organizations WHERE id = $1;

-- name: GetOrgByReferral :one
SELECT * FROM organizations WHERE referral_code = $1;

-- name: OrgRole :one
SELECT role FROM organization_members WHERE org_id = $1 AND user_id = $2;

-- name: OrgsOfUser :many
SELECT o.*, m.role FROM organization_members m JOIN organizations o ON o.id = m.org_id
WHERE m.user_id = $1 ORDER BY o.created_at;

-- name: PersonalOrgOf :one
SELECT o.* FROM organization_members m JOIN organizations o ON o.id = m.org_id
WHERE m.user_id = $1 AND m.role = 'owner' AND o.type = 'merchant'
ORDER BY o.created_at LIMIT 1;

-- name: InsertPartnerProfile :exec
INSERT INTO partner_profiles (org_id, website, services, team_size, agreement_version, agreement_accepted_at, agreement_ip)
VALUES ($1, $2, $3, $4, $5, now(), $6);

-- name: UpsertMerchantProfile :exec
INSERT INTO merchant_profiles (user_id, selling_now, selling_where, revenue_band, industry) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id) DO UPDATE SET selling_now = excluded.selling_now, selling_where = excluded.selling_where,
  revenue_band = excluded.revenue_band, industry = excluded.industry;

-- name: InsertSignupAttribution :exec
INSERT INTO signup_attribution (user_id, signup_type, utm, referral_org_id, landing_url) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id) DO NOTHING;

-- name: ChooserStores :many
-- Every store the user can open, most recently opened first.
SELECT s.id, s.handle::text AS handle, s.name, s.status, s.is_development, s.org_id, o.name AS org_name,
       m.kind, p.key AS plan_key, v.last_opened_at
FROM store_members m
JOIN stores s ON s.id = m.store_id
LEFT JOIN organizations o ON o.id = s.org_id
LEFT JOIN subscriptions sub ON sub.store_id = s.id
LEFT JOIN plans p ON p.id = sub.plan_id
LEFT JOIN user_store_visits v ON v.user_id = m.user_id AND v.store_id = s.id
WHERE m.user_id = sqlc.arg('user_id') AND m.status = 'active' AND (m.expires_at IS NULL OR m.expires_at > now())
  AND s.status <> 'closed'
  AND (sqlc.narg('q')::text IS NULL OR s.name ILIKE '%' || sqlc.narg('q') || '%' OR s.handle ILIKE '%' || sqlc.narg('q') || '%')
  AND (sqlc.narg('org_id')::uuid IS NULL OR s.org_id = sqlc.narg('org_id'))
ORDER BY v.last_opened_at DESC NULLS LAST, s.created_at DESC
LIMIT sqlc.arg('lim') OFFSET sqlc.arg('off');

-- name: RecordVisit :exec
INSERT INTO user_store_visits (user_id, store_id) VALUES ($1, $2)
ON CONFLICT (user_id, store_id) DO UPDATE SET last_opened_at = now();

-- name: InsertOrgInvitation :exec
INSERT INTO organization_invitations (id, org_id, email, role, token_hash, invited_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: AcceptOrgInvitation :one
UPDATE organization_invitations SET accepted_at = now()
WHERE token_hash = $1 AND accepted_at IS NULL AND expires_at > now()
RETURNING *;

-- name: StoreIDByHost :one
SELECT store_id FROM domains_index WHERE hostname = $1;

-- name: StoreIDByHandle :one
SELECT id FROM stores WHERE handle = $1;

-- name: GetStoreBasics :one
SELECT id, handle::text AS handle, name, org_id, is_development, status FROM stores WHERE id = $1;

-- name: InsertCollabRequest :one
INSERT INTO collaborator_requests (id, store_id, partner_org_id, requested_by_user_id, permissions, message, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: CollabRequestsForStore :many
SELECT r.*, o.name AS partner_name FROM collaborator_requests r JOIN organizations o ON o.id = r.partner_org_id
WHERE r.store_id = $1 AND (sqlc.narg('status')::collab_status IS NULL OR r.status = sqlc.narg('status'))
ORDER BY r.created_at DESC LIMIT 200;

-- name: CollabRequestsOfPartner :many
SELECT r.*, s.name AS store_name, s.handle::text AS store_handle FROM collaborator_requests r JOIN stores s ON s.id = r.store_id
WHERE r.partner_org_id = $1 ORDER BY r.created_at DESC LIMIT 200;

-- name: DecideCollabRequest :one
UPDATE collaborator_requests SET status = $3, decided_by = $4, decided_at = now()
WHERE id = $1 AND store_id = $2 AND status = 'pending' AND expires_at > now()
RETURNING *;

-- name: InsertCollaboratorMember :exec
INSERT INTO store_members (store_id, user_id, kind, permissions, status, accepted_at, expires_at)
VALUES ($1, $2, 'collaborator', $3, 'active', now(), $4)
ON CONFLICT (store_id, user_id) DO NOTHING;

-- name: InsertTransfer :one
INSERT INTO store_transfers (id, store_id, from_org_id, to_email, token_hash, keep_collaborator, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetPendingTransferByToken :one
SELECT * FROM store_transfers WHERE token_hash = $1 AND status = 'pending' AND expires_at > now() FOR UPDATE;

-- name: CompleteTransfer :exec
UPDATE store_transfers SET status = 'accepted', to_org_id = $2, accepted_at = now() WHERE id = $1;

-- name: ExpireTransfers :execrows
UPDATE store_transfers SET status = 'expired' WHERE status = 'pending' AND expires_at <= now();

-- name: TransfersOfOrg :many
SELECT t.*, s.name AS store_name, s.handle::text AS store_handle FROM store_transfers t JOIN stores s ON s.id = t.store_id
WHERE t.from_org_id = $1 ORDER BY t.created_at DESC LIMIT 200;

-- name: MoveStoreToOrg :exec
-- The client's trial starts now (development stores are 'active' while built).
UPDATE stores SET org_id = $2, is_development = false,
  status = CASE WHEN is_development THEN 'trial'::store_status ELSE status END, version = version + 1
WHERE id = $1;

-- name: StoreOwner :one
SELECT user_id FROM store_members WHERE store_id = $1 AND kind = 'owner';

-- name: DemoteOwner :exec
-- Transfer: the partner's owner seat becomes a collaborator seat (or is removed).
UPDATE store_members SET kind = 'collaborator', permissions = $3, version = version + 1
WHERE store_id = $1 AND user_id = $2 AND kind = 'owner';

-- name: RemoveMember :exec
DELETE FROM store_members WHERE store_id = $1 AND user_id = $2;

-- name: UpsertOwner :exec
INSERT INTO store_members (store_id, user_id, kind, accepted_at) VALUES ($1, $2, 'owner', now())
ON CONFLICT (store_id, user_id) DO UPDATE SET kind = 'owner', role_key = NULL, role_id = NULL, permissions = '{}',
  location_ids = NULL, status = 'active', expires_at = NULL, version = store_members.version + 1;

-- name: InsertReferral :exec
INSERT INTO partner_referrals (id, partner_org_id, store_id, source, share_percent, share_months, ends_at)
VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (store_id) DO NOTHING;

-- name: PartnerStores :many
-- Development stores owned by the partner org, and client stores where a
-- partner org member is a collaborator.
SELECT DISTINCT s.id, s.handle::text AS handle, s.name, s.status, s.is_development, (s.org_id = sqlc.arg('org_id')) AS owned
FROM stores s
LEFT JOIN store_members m ON m.store_id = s.id AND m.kind = 'collaborator'
  AND m.user_id IN (SELECT user_id FROM organization_members WHERE org_id = sqlc.arg('org_id'))
WHERE s.status <> 'closed' AND (s.org_id = sqlc.arg('org_id') OR m.user_id IS NOT NULL)
ORDER BY s.name LIMIT 500;

-- name: PartnerEarnings :many
SELECT * FROM partner_earnings WHERE partner_org_id = $1 ORDER BY created_at DESC LIMIT 500;

-- name: PartnerPayouts :many
SELECT * FROM partner_payouts WHERE partner_org_id = $1 ORDER BY created_at DESC LIMIT 200;
