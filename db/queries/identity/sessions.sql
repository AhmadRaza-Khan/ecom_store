-- name: CreateSession :one
INSERT INTO user_sessions (id, user_id, token_hash, ip, user_agent, device_hash, amr, auth_time, mfa_at,
                           idle_expires_at, absolute_expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetActiveSessionByTokenHash :one
SELECT * FROM user_sessions
WHERE token_hash = $1 AND revoked_at IS NULL
  AND idle_expires_at > now() AND absolute_expires_at > now();

-- name: GetActiveSession :one
SELECT * FROM user_sessions
WHERE id = $1 AND revoked_at IS NULL
  AND idle_expires_at > now() AND absolute_expires_at > now();

-- name: TouchSession :exec
UPDATE user_sessions
SET last_seen_at = now(), idle_expires_at = least($2, absolute_expires_at), ip = $3, user_agent = $4
WHERE id = $1;

-- name: ReauthenticateSession :one
-- Step-up / re-login: refresh auth_time, replace amr, record MFA time.
UPDATE user_sessions SET amr = $2, auth_time = now(), mfa_at = coalesce($3, mfa_at)
WHERE id = $1 AND revoked_at IS NULL
RETURNING *;

-- name: ListActiveSessions :many
SELECT * FROM user_sessions
WHERE user_id = $1 AND revoked_at IS NULL
  AND idle_expires_at > now() AND absolute_expires_at > now()
ORDER BY last_seen_at DESC;

-- name: RevokeSession :one
UPDATE user_sessions SET revoked_at = now(), revoke_reason = $3
WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
RETURNING id;

-- name: RevokeOtherSessions :many
-- Revokes all of a user's sessions except keep_id (pass uuid.Nil to revoke all).
UPDATE user_sessions SET revoked_at = now(), revoke_reason = $3
WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
RETURNING id;

-- name: DeviceSeenRecently :one
SELECT EXISTS (
  SELECT 1 FROM user_sessions
  WHERE user_id = $1 AND device_hash = $2 AND created_at > now() - interval '90 days');
