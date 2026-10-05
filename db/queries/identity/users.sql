-- name: CreateUser :one
INSERT INTO users (id, email, name, locale, timezone, email_verified_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: MarkEmailVerified :exec
UPDATE users SET email_verified_at = coalesce(email_verified_at, now()), version = version + 1
WHERE id = $1;

-- name: ChangeUserEmail :exec
-- The new address was proven by clicking the link sent to it.
UPDATE users SET email = $2, email_verified_at = now(), version = version + 1 WHERE id = $1;

-- name: UpdateUserProfile :one
UPDATE users SET name = $2, locale = $3, timezone = $4, version = version + 1
WHERE id = $1 AND version = $5
RETURNING *;

-- name: SetUserStatus :exec
UPDATE users SET status = $2, version = version + 1 WHERE id = $1;

-- name: GetPassword :one
SELECT * FROM user_passwords WHERE user_id = $1;

-- name: UpsertPassword :exec
INSERT INTO user_passwords (user_id, hash) VALUES ($1, $2)
ON CONFLICT (user_id) DO UPDATE SET hash = excluded.hash, updated_at = now();

-- name: CreateIdentity :exec
INSERT INTO user_identities (id, user_id, provider, provider_subject, email)
VALUES ($1, $2, $3, $4, $5);

-- name: GetIdentity :one
SELECT * FROM user_identities WHERE provider = $1 AND provider_subject = $2;

-- name: ListIdentities :many
SELECT * FROM user_identities WHERE user_id = $1 ORDER BY created_at;

-- name: CreateAuthToken :exec
INSERT INTO auth_tokens (id, user_id, purpose, token_hash, payload, expires_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ConsumeAuthToken :one
-- Single use: only one concurrent caller can consume a token.
UPDATE auth_tokens SET used_at = now()
WHERE token_hash = $1 AND purpose = $2 AND used_at IS NULL AND expires_at > now()
RETURNING *;

-- name: InvalidateAuthTokens :exec
UPDATE auth_tokens SET used_at = now()
WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL;

-- name: InsertLoginAttempt :exec
INSERT INTO login_attempts (id, email, user_id, ip, success, reason)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateOnboarding :one
UPDATE users SET name = $2, country = $3, phone = $4, locale = $5, onboarded_at = coalesce(onboarded_at, now()),
  version = version + 1
WHERE id = $1
RETURNING *;
