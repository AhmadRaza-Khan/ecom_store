-- name: GetMember :one
SELECT * FROM store_members WHERE user_id = $1;

-- name: ListMembers :many
SELECT * FROM store_members ORDER BY (kind = 'owner') DESC, created_at;

-- name: GetOwner :one
SELECT * FROM store_members WHERE kind = 'owner';

-- name: InsertMember :one
INSERT INTO store_members (store_id, user_id, kind, role_key, role_id, permissions, location_ids, status,
                           invited_by, invited_at, accepted_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'active', $8, $9, $10, $11)
RETURNING *;

-- name: UpdateMember :one
UPDATE store_members
SET role_key = $2, role_id = $3, permissions = $4, location_ids = $5, status = $6, version = version + 1
WHERE user_id = $1 AND version = $7 AND kind <> 'owner'
RETURNING *;

-- name: DeleteMember :one
DELETE FROM store_members WHERE user_id = $1 AND kind <> 'owner' RETURNING *;

-- name: SetMemberKind :exec
-- Ownership transfer: demote / promote in one transaction.
UPDATE store_members SET kind = $2, role_key = $3, role_id = NULL, permissions = '{}', location_ids = NULL,
       status = 'active', expires_at = NULL, version = version + 1
WHERE user_id = $1;

-- name: GetRole :one
SELECT * FROM roles WHERE id = $1;

-- name: ListRoles :many
SELECT * FROM roles ORDER BY name;

-- name: InsertRole :one
INSERT INTO roles (store_id, id, name, permissions) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: UpdateRole :one
UPDATE roles SET name = $2, permissions = $3, version = version + 1 WHERE id = $1 AND version = $4 RETURNING *;

-- name: DeleteRole :one
DELETE FROM roles WHERE id = $1 RETURNING *;

-- name: CountRoleMembers :one
SELECT count(*) FROM store_members WHERE role_id = $1;

-- name: InsertInvitation :one
INSERT INTO store_invitations (store_id, id, email, role_key, role_id, permissions, location_ids, token_hash, invited_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: ListPendingInvitations :many
SELECT * FROM store_invitations WHERE accepted_at IS NULL AND revoked_at IS NULL ORDER BY created_at DESC;

-- name: GetInvitationByToken :one
SELECT * FROM store_invitations WHERE token_hash = $1;

-- name: AcceptInvitation :one
UPDATE store_invitations SET accepted_at = now()
WHERE id = $1 AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()
RETURNING *;

-- name: RevokeInvitation :one
UPDATE store_invitations SET revoked_at = now()
WHERE id = $1 AND accepted_at IS NULL AND revoked_at IS NULL
RETURNING *;

-- name: InsertOwnershipTransfer :one
INSERT INTO ownership_transfers (store_id, id, from_user_id, to_user_id, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetOwnershipTransferByToken :one
SELECT * FROM ownership_transfers WHERE token_hash = $1;

-- name: AcceptOwnershipTransfer :one
UPDATE ownership_transfers SET accepted_at = now(), cooling_until = $2
WHERE id = $1 AND accepted_at IS NULL AND cancelled_at IS NULL AND expires_at > now()
RETURNING *;

-- name: CancelPendingOwnershipTransfers :exec
UPDATE ownership_transfers SET cancelled_at = now() WHERE accepted_at IS NULL AND cancelled_at IS NULL;

-- name: PayoutCoolingUntil :one
SELECT coalesce(max(cooling_until), 'epoch'::timestamptz)::timestamptz FROM ownership_transfers WHERE accepted_at IS NOT NULL;

-- name: StoresOfUser :many
SELECT stores_of_user AS store_id FROM stores_of_user($1);

-- name: StoreOfInvitation :one
SELECT store_of_invitation($1)::uuid;

-- name: StoreOfOwnershipTransfer :one
SELECT store_of_ownership_transfer($1)::uuid;

-- name: CountSeatsUsed :one
-- Staff seats: active/suspended staff plus pending invitations. Owner and
-- collaborators don't use seats.
SELECT (SELECT count(*) FROM store_members WHERE kind = 'staff')
     + (SELECT count(*) FROM store_invitations WHERE accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now());
