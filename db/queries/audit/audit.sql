-- name: InsertAuditEvent :exec
INSERT INTO audit_events (store_id, id, occurred_at, actor_type, actor_id, actor_name_snapshot, ip, user_agent,
                          request_id, action, resource_type, resource_id, changes, metadata)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: ListAuditEvents :many
-- Newest first; keyset pagination on (occurred_at, id).
SELECT * FROM audit_events
WHERE (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
  AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
  AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
  AND (sqlc.narg('from_time')::timestamptz IS NULL OR occurred_at >= sqlc.narg('from_time'))
  AND (sqlc.narg('to_time')::timestamptz IS NULL OR occurred_at < sqlc.narg('to_time'))
  AND (sqlc.narg('before_time')::timestamptz IS NULL
       OR (occurred_at, id) < (sqlc.narg('before_time')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg('lim');

-- name: InsertPlatformAuditEvent :exec
INSERT INTO platform_audit_events (id, actor_type, actor_id, ip, user_agent, request_id, action,
                                   resource_type, resource_id, metadata, security)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);
