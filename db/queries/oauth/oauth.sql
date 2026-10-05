-- name: GetClient :one
SELECT * FROM oauth_clients WHERE id = $1;

-- name: UpsertClient :exec
INSERT INTO oauth_clients (id, name, client_type, secret_hash, redirect_uris, post_logout_redirect_uris,
                           grant_types, response_types, scopes, audience, first_party, require_par, owner_store_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (id) DO UPDATE SET
  name = excluded.name, client_type = excluded.client_type, secret_hash = excluded.secret_hash,
  redirect_uris = excluded.redirect_uris, post_logout_redirect_uris = excluded.post_logout_redirect_uris,
  grant_types = excluded.grant_types, response_types = excluded.response_types, scopes = excluded.scopes,
  audience = excluded.audience, first_party = excluded.first_party, require_par = excluded.require_par,
  owner_store_id = excluded.owner_store_id;

-- name: CreateAuthCode :exec
INSERT INTO oauth_auth_codes (signature, request_id, request, expires_at) VALUES ($1, $2, $3, $4);

-- name: GetAuthCode :one
SELECT * FROM oauth_auth_codes WHERE signature = $1;

-- name: InvalidateAuthCode :exec
UPDATE oauth_auth_codes SET active = false WHERE signature = $1;

-- name: CreateAccessToken :exec
INSERT INTO oauth_access_tokens (signature, request_id, request, expires_at) VALUES ($1, $2, $3, $4);

-- name: GetAccessToken :one
SELECT * FROM oauth_access_tokens WHERE signature = $1;

-- name: DeleteAccessToken :exec
DELETE FROM oauth_access_tokens WHERE signature = $1;

-- name: DeleteAccessTokensByRequestID :exec
DELETE FROM oauth_access_tokens WHERE request_id = $1;

-- name: CreateRefreshToken :exec
INSERT INTO oauth_refresh_tokens (signature, request_id, access_signature, request, client_id, user_id,
                                  session_id, expires_at, absolute_expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: GetRefreshToken :one
SELECT * FROM oauth_refresh_tokens WHERE signature = $1;

-- name: FamilyAbsoluteExpiry :one
-- The absolute lifetime is anchored to the family's first token (no rows for a new family).
SELECT absolute_expires_at FROM oauth_refresh_tokens WHERE request_id = $1 ORDER BY created_at LIMIT 1;

-- name: DeleteRefreshToken :exec
DELETE FROM oauth_refresh_tokens WHERE signature = $1;

-- name: RotateRefreshTokens :exec
-- Marks the family's active tokens as used. Presenting one again is reuse.
UPDATE oauth_refresh_tokens SET active = false WHERE request_id = $1 AND active;

-- name: RevokeRefreshFamily :exec
UPDATE oauth_refresh_tokens SET active = false, revoked_at = coalesce(revoked_at, now())
WHERE request_id = $1;

-- name: RevokeRefreshFamiliesBySession :many
UPDATE oauth_refresh_tokens SET active = false, revoked_at = coalesce(revoked_at, now())
WHERE session_id = $1 AND revoked_at IS NULL
RETURNING request_id;

-- name: RevokeRefreshFamiliesByUser :many
UPDATE oauth_refresh_tokens SET active = false, revoked_at = coalesce(revoked_at, now())
WHERE user_id = $1 AND revoked_at IS NULL
RETURNING request_id;

-- name: CreatePKCE :exec
INSERT INTO oauth_pkce (signature, request, expires_at) VALUES ($1, $2, $3);

-- name: GetPKCE :one
SELECT * FROM oauth_pkce WHERE signature = $1;

-- name: DeletePKCE :exec
DELETE FROM oauth_pkce WHERE signature = $1;

-- name: CreateOIDC :exec
INSERT INTO oauth_oidc (signature, request, expires_at) VALUES ($1, $2, $3);

-- name: GetOIDC :one
SELECT * FROM oauth_oidc WHERE signature = $1;

-- name: DeleteOIDC :exec
DELETE FROM oauth_oidc WHERE signature = $1;

-- name: CreatePAR :exec
INSERT INTO oauth_par (request_uri, request, expires_at) VALUES ($1, $2, $3);

-- name: GetPAR :one
SELECT * FROM oauth_par WHERE request_uri = $1 AND expires_at > now();

-- name: DeletePAR :exec
DELETE FROM oauth_par WHERE request_uri = $1;

-- name: JTIExists :one
SELECT EXISTS (SELECT 1 FROM oauth_jti_denylist WHERE jti = $1 AND expires_at > now());

-- name: InsertJTI :exec
INSERT INTO oauth_jti_denylist (jti, expires_at) VALUES ($1, $2)
ON CONFLICT (jti) DO UPDATE SET expires_at = excluded.expires_at;

-- name: ListActiveSigningKeys :many
SELECT * FROM oauth_signing_keys WHERE retired_at IS NULL ORDER BY created_at DESC;

-- name: InsertSigningKey :exec
INSERT INTO oauth_signing_keys (kid, alg, private_key_encrypted, public_jwk) VALUES ($1, $2, $3, $4);

-- name: RetireOldSigningKeys :exec
-- Keep the newest `keep` keys active.
UPDATE oauth_signing_keys SET retired_at = now()
WHERE retired_at IS NULL
  AND kid NOT IN (SELECT kid FROM oauth_signing_keys WHERE retired_at IS NULL ORDER BY created_at DESC LIMIT $1);

-- name: GetConsent :one
SELECT * FROM oauth_consents WHERE user_id = $1 AND client_id = $2 AND revoked_at IS NULL;

-- name: UpsertConsent :exec
INSERT INTO oauth_consents (user_id, client_id, scopes) VALUES ($1, $2, $3)
ON CONFLICT (user_id, client_id) DO UPDATE SET scopes = excluded.scopes, granted_at = now(), revoked_at = NULL;

-- name: DeleteExpiredOAuthRows :exec
WITH a AS (DELETE FROM oauth_auth_codes WHERE expires_at < now() - interval '1 day'),
     t AS (DELETE FROM oauth_access_tokens WHERE expires_at < now() - interval '1 day'),
     r AS (DELETE FROM oauth_refresh_tokens WHERE absolute_expires_at < now() OR revoked_at < now() - interval '7 days'),
     p AS (DELETE FROM oauth_pkce WHERE expires_at < now() - interval '1 day'),
     o AS (DELETE FROM oauth_oidc WHERE expires_at < now() - interval '1 day'),
     j AS (DELETE FROM oauth_jti_denylist WHERE expires_at < now())
DELETE FROM oauth_par WHERE expires_at < now();
