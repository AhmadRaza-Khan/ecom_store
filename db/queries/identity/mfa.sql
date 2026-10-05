-- name: UpsertTOTP :exec
-- A new enrolment replaces any unconfirmed or old secret; it is inactive until confirmed.
INSERT INTO user_mfa_totp (user_id, secret_encrypted) VALUES ($1, $2)
ON CONFLICT (user_id) DO UPDATE
SET secret_encrypted = excluded.secret_encrypted, confirmed_at = NULL, last_used_step = 0, created_at = now();

-- name: GetTOTP :one
SELECT * FROM user_mfa_totp WHERE user_id = $1;

-- name: ConfirmTOTP :exec
UPDATE user_mfa_totp SET confirmed_at = now() WHERE user_id = $1;

-- name: UseTOTPStep :one
-- Atomic replay protection: a time step can be used once, and never an older one.
UPDATE user_mfa_totp SET last_used_step = $2
WHERE user_id = $1 AND last_used_step < $2
RETURNING user_id;

-- name: DeleteTOTP :exec
DELETE FROM user_mfa_totp WHERE user_id = $1;

-- name: CreateWebAuthnCredential :exec
INSERT INTO user_webauthn_credentials (id, user_id, credential_id, credential, sign_count, nickname, is_passkey)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListWebAuthnCredentials :many
SELECT * FROM user_webauthn_credentials WHERE user_id = $1 ORDER BY created_at;

-- name: GetWebAuthnCredential :one
SELECT * FROM user_webauthn_credentials WHERE credential_id = $1;

-- name: UpdateWebAuthnCredentialUse :exec
UPDATE user_webauthn_credentials SET credential = $2, sign_count = $3, last_used_at = now()
WHERE credential_id = $1;

-- name: RenameWebAuthnCredential :one
UPDATE user_webauthn_credentials SET nickname = $3 WHERE id = $1 AND user_id = $2 RETURNING id;

-- name: DeleteWebAuthnCredential :one
DELETE FROM user_webauthn_credentials WHERE id = $1 AND user_id = $2 RETURNING id;

-- name: DeleteRecoveryCodes :exec
DELETE FROM user_recovery_codes WHERE user_id = $1;

-- name: CreateRecoveryCode :exec
INSERT INTO user_recovery_codes (id, user_id, code_hash) VALUES ($1, $2, $3);

-- name: ListUnusedRecoveryCodes :many
SELECT * FROM user_recovery_codes WHERE user_id = $1 AND used_at IS NULL;

-- name: UseRecoveryCode :one
UPDATE user_recovery_codes SET used_at = now() WHERE id = $1 AND used_at IS NULL RETURNING id;
