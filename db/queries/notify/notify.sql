-- name: InsertMessage :one
-- Idempotent per (event, type, recipient): never double-send (specs 23 §5).
INSERT INTO messages (store_id, id, type, channel, recipient, locale, subject, related_type, related_id, event_id)
VALUES ($1, $2, $3, 'email', $4, $5, $6, $7, $8, $9)
ON CONFLICT (store_id, event_id, type, recipient) DO NOTHING
RETURNING *;

-- name: GetMessage :one
SELECT * FROM messages WHERE id = $1;

-- name: MarkMessageSent :exec
UPDATE messages SET status = 'sent', provider = $2, provider_id = $3, sent_at = now(), error = NULL WHERE id = $1;

-- name: SetMessageStatus :exec
UPDATE messages SET status = $2, error = $3 WHERE id = $1;

-- name: ListMessages :many
SELECT * FROM messages
WHERE (sqlc.narg('related_type')::text IS NULL OR related_type = sqlc.narg('related_type'))
  AND (sqlc.narg('related_id')::text IS NULL OR related_id = sqlc.narg('related_id'))
ORDER BY created_at DESC
LIMIT sqlc.arg('lim');

-- name: InsertAdminNotification :one
INSERT INTO admin_notifications (store_id, id, user_id, type, title, body, link, severity, permission, vars)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: ListAdminNotifications :many
-- What this user may see: addressed to them or everyone, and permission held.
SELECT n.*, (r.user_id IS NOT NULL)::boolean AS read
FROM admin_notifications n
LEFT JOIN admin_notification_reads r ON r.notification_id = n.id AND r.user_id = sqlc.arg('user_id')
WHERE (n.user_id IS NULL OR n.user_id = sqlc.arg('user_id'))
  AND (n.permission = '' OR n.permission = ANY(sqlc.arg('permissions')::text[]))
ORDER BY n.created_at DESC
LIMIT sqlc.arg('lim');

-- name: CountUnreadAdminNotifications :one
SELECT count(*) FROM admin_notifications n
WHERE (n.user_id IS NULL OR n.user_id = sqlc.arg('user_id'))
  AND (n.permission = '' OR n.permission = ANY(sqlc.arg('permissions')::text[]))
  AND NOT EXISTS (SELECT 1 FROM admin_notification_reads r WHERE r.notification_id = n.id AND r.user_id = sqlc.arg('user_id'));

-- name: MarkAdminNotificationRead :exec
INSERT INTO admin_notification_reads (store_id, notification_id, user_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: MarkAllAdminNotificationsRead :exec
INSERT INTO admin_notification_reads (store_id, notification_id, user_id)
SELECT n.store_id, n.id, sqlc.arg('user_id') FROM admin_notifications n
WHERE (n.user_id IS NULL OR n.user_id = sqlc.arg('user_id'))
  AND (n.permission = '' OR n.permission = ANY(sqlc.arg('permissions')::text[]))
ON CONFLICT DO NOTHING;

-- name: ListNotificationSettings :many
SELECT * FROM notification_settings ORDER BY type;

-- name: UpsertNotificationSetting :exec
INSERT INTO notification_settings (store_id, type, channel, enabled) VALUES ($1, $2, 'email', $3)
ON CONFLICT (store_id, type, channel) DO UPDATE SET enabled = excluded.enabled, updated_at = now();

-- name: NotificationEnabled :one
SELECT coalesce((SELECT enabled FROM notification_settings WHERE type = $1 AND channel = 'email'), true)::boolean;

-- name: MessageByProviderID :one
SELECT f.store_id::uuid AS store_id, f.id::uuid AS id, f.recipient::text AS recipient
FROM message_by_provider_id(sqlc.arg('provider_id')::text) f;

-- ---------- platform (suppressions span stores) ----------

-- name: IsSuppressed :one
SELECT EXISTS (SELECT 1 FROM suppressions WHERE address = $2 AND (store_id IS NULL OR store_id = $1));

-- name: InsertSuppression :exec
INSERT INTO suppressions (id, store_id, address, reason) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING;

-- name: ListStoreSuppressions :many
SELECT * FROM suppressions WHERE store_id = $1 OR store_id IS NULL ORDER BY created_at DESC LIMIT 500;
