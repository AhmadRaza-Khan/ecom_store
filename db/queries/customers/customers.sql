-- ---------- customers ----------

-- name: GetCustomer :one
SELECT * FROM customers WHERE id = $1 AND deleted_at IS NULL;

-- name: GetCustomerAny :one
-- Includes merged and deleted rows (merge redirects).
SELECT * FROM customers WHERE id = $1;

-- name: GetCustomerForUpdate :one
SELECT * FROM customers WHERE id = $1 AND deleted_at IS NULL FOR UPDATE;

-- name: CustomerByEmail :one
SELECT * FROM customers WHERE email = $1 AND deleted_at IS NULL;

-- name: CustomerByPhone :one
SELECT * FROM customers WHERE phone = $1 AND deleted_at IS NULL;

-- name: InsertCustomer :one
INSERT INTO customers (store_id, id, email, phone, first_name, last_name, locale, state, note, tax_exempt, tax_exemptions,
  email_marketing_state, email_opt_in_level, email_consent_updated_at, sms_marketing_state, sms_opt_in_level, sms_consent_updated_at, currency)
VALUES (@store_id, @id, @email, @phone, @first_name, @last_name, @locale, @state, @note, @tax_exempt, @tax_exemptions,
  @email_marketing_state, @email_opt_in_level, @email_consent_updated_at, @sms_marketing_state, @sms_opt_in_level, @sms_consent_updated_at, @currency)
RETURNING *;

-- name: UpdateCustomer :one
UPDATE customers SET email = @email, phone = @phone, first_name = @first_name, last_name = @last_name, locale = @locale,
  state = @state, note = @note, tax_exempt = @tax_exempt, tax_exemptions = @tax_exemptions, version = version + 1
WHERE id = @id AND deleted_at IS NULL
RETURNING *;

-- name: SetEmailMarketing :exec
UPDATE customers SET email_marketing_state = @state, email_opt_in_level = @opt_in_level, email_consent_updated_at = now(), version = version + 1
WHERE id = @id;

-- name: SetSMSMarketing :exec
UPDATE customers SET sms_marketing_state = @state, sms_opt_in_level = @opt_in_level, sms_consent_updated_at = now(), version = version + 1
WHERE id = @id;

-- name: SetCustomerState :exec
UPDATE customers SET state = @state, version = version + 1 WHERE id = @id AND deleted_at IS NULL;

-- name: SoftDeleteCustomer :exec
UPDATE customers SET deleted_at = now(), version = version + 1 WHERE id = $1 AND deleted_at IS NULL;

-- name: MarkMerged :exec
UPDATE customers SET merged_into_id = @into_id, deleted_at = now(), version = version + 1 WHERE id = @id;

-- name: AddOrderStats :exec
-- Order stats move here from the merged customer (and from orders, module 13).
UPDATE customers SET orders_count = orders_count + @orders_count, total_spent = total_spent + @total_spent,
  first_order_at = CASE WHEN first_order_at IS NULL OR @first_order_at::timestamptz < first_order_at THEN @first_order_at ELSE first_order_at END,
  last_order_at = CASE WHEN last_order_at IS NULL OR @last_order_at::timestamptz > last_order_at THEN @last_order_at ELSE last_order_at END,
  version = version + 1
WHERE id = @id;

-- name: EraseCustomer :exec
UPDATE customers SET email = NULL, phone = NULL, first_name = '', last_name = '', note = '', locale = '', tax_exemptions = '{}',
  state = 'disabled', email_marketing_state = 'not_subscribed', sms_marketing_state = 'not_subscribed', erased_at = now(), version = version + 1
WHERE id = $1;

-- name: CountCustomers :one
SELECT count(*) FROM customers WHERE deleted_at IS NULL;

-- ---------- tags ----------

-- name: CustomerTags :many
SELECT tag FROM customer_tags WHERE customer_id = $1 ORDER BY lower(tag);

-- name: TagsForCustomers :many
SELECT customer_id, tag FROM customer_tags WHERE customer_id = ANY(@ids::uuid[]) ORDER BY lower(tag);

-- name: DeleteCustomerTags :exec
DELETE FROM customer_tags WHERE customer_id = $1;

-- name: AddCustomerTags :exec
INSERT INTO customer_tags (store_id, customer_id, tag)
SELECT @store_id, @customer_id, t FROM unnest(@tags::text[]) AS t
ON CONFLICT DO NOTHING;

-- name: TopCustomerTags :many
SELECT min(t.tag)::text AS tag, count(*) AS customers
FROM customer_tags t JOIN customers c ON c.store_id = t.store_id AND c.id = t.customer_id AND c.deleted_at IS NULL
GROUP BY lower(t.tag) ORDER BY count(*) DESC, lower(t.tag) LIMIT 250;

-- ---------- addresses ----------

-- name: ListAddresses :many
SELECT * FROM customer_addresses WHERE customer_id = $1 ORDER BY is_default DESC, created_at;

-- name: GetAddress :one
SELECT * FROM customer_addresses WHERE customer_id = @customer_id AND id = @id;

-- name: DefaultAddresses :many
SELECT * FROM customer_addresses WHERE customer_id = ANY(@ids::uuid[]) AND is_default;

-- name: CountAddresses :one
SELECT count(*) FROM customer_addresses WHERE customer_id = $1;

-- name: InsertAddress :one
INSERT INTO customer_addresses (store_id, id, customer_id, first_name, last_name, company, address1, address2, city, province_code, zip,
  country_code, phone, extra, latitude, longitude, is_default)
VALUES (@store_id, @id, @customer_id, @first_name, @last_name, @company, @address1, @address2, @city, @province_code, @zip,
  @country_code, @phone, @extra, @latitude, @longitude, @is_default)
RETURNING *;

-- name: UpdateAddress :one
UPDATE customer_addresses SET first_name = @first_name, last_name = @last_name, company = @company, address1 = @address1, address2 = @address2,
  city = @city, province_code = @province_code, zip = @zip, country_code = @country_code, phone = @phone, extra = @extra,
  latitude = @latitude, longitude = @longitude
WHERE customer_id = @customer_id AND id = @id
RETURNING *;

-- name: DeleteAddress :execrows
DELETE FROM customer_addresses WHERE customer_id = @customer_id AND id = @id;

-- name: DeleteAllAddresses :exec
DELETE FROM customer_addresses WHERE customer_id = $1;

-- name: ClearDefaultAddress :exec
UPDATE customer_addresses SET is_default = false WHERE customer_id = $1 AND is_default;

-- name: SetDefaultAddress :exec
UPDATE customer_addresses SET is_default = true WHERE customer_id = @customer_id AND id = @id;

-- name: OldestAddress :one
SELECT id FROM customer_addresses WHERE customer_id = $1 ORDER BY created_at LIMIT 1;

-- name: MoveAddresses :exec
UPDATE customer_addresses SET customer_id = @to_id, is_default = false WHERE customer_id = @from_id;

-- ---------- marketing consents ----------

-- name: InsertConsent :exec
INSERT INTO customer_marketing_consents (store_id, id, customer_id, channel, state, opt_in_level, source, ip, actor)
VALUES (@store_id, @id, @customer_id, @channel, @state, @opt_in_level, @source, @ip, @actor);

-- name: ListConsents :many
-- History is append-only, so it stays on merged customers; include theirs.
SELECT * FROM customer_marketing_consents
WHERE customer_id = $1 OR customer_id IN (SELECT m.id FROM customers m WHERE m.merged_into_id = $1)
ORDER BY created_at DESC, id LIMIT 200;

-- name: BlankConsentIPs :exec
UPDATE customer_marketing_consents SET ip = NULL WHERE customer_id = $1 AND ip IS NOT NULL;

-- ---------- timeline ----------

-- name: InsertEvent :one
INSERT INTO customer_events (store_id, id, customer_id, kind, verb, message, data, author_type, author_id, author_name)
VALUES (@store_id, @id, @customer_id, @kind, @verb, @message, @data, @author_type, @author_id, @author_name)
RETURNING *;

-- name: ListEvents :many
SELECT * FROM customer_events
WHERE customer_id = @customer_id
  AND (sqlc.narg('before_at')::timestamptz IS NULL OR (created_at, id) < (sqlc.narg('before_at')::timestamptz, sqlc.narg('before_id')::uuid))
ORDER BY created_at DESC, id DESC
LIMIT @lim;

-- name: GetComment :one
SELECT * FROM customer_events WHERE customer_id = @customer_id AND id = @id AND kind = 'comment';

-- name: UpdateComment :one
UPDATE customer_events SET message = @message, edited_at = now()
WHERE customer_id = @customer_id AND id = @id AND kind = 'comment'
RETURNING *;

-- name: DeleteComment :execrows
DELETE FROM customer_events WHERE customer_id = @customer_id AND id = @id AND kind = 'comment';

-- name: MoveEvents :exec
UPDATE customer_events SET customer_id = @to_id WHERE customer_id = @from_id;

-- name: EraseEventText :exec
-- Erasure keeps the timeline skeleton (who did what, when) but drops free text.
UPDATE customer_events SET message = '', data = '{}' WHERE customer_id = $1;

-- ---------- segments ----------

-- name: ListSegments :many
SELECT * FROM segments ORDER BY default_key IS NULL, name;

-- name: GetSegment :one
SELECT * FROM segments WHERE id = $1;

-- name: InsertSegment :one
INSERT INTO segments (store_id, id, name, query, ast, default_key)
VALUES (@store_id, @id, @name, @query, @ast, @default_key)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: UpdateSegment :one
UPDATE segments SET name = @name, query = @query, ast = @ast, last_count = NULL, last_computed_at = NULL, materialized_at = NULL, version = version + 1
WHERE id = @id AND version = @version
RETURNING *;

-- name: SetSegmentAST :exec
UPDATE segments SET ast = @ast WHERE id = @id;

-- name: SetSegmentCount :exec
UPDATE segments SET last_count = @last_count, last_computed_at = now() WHERE id = @id;

-- name: DeleteSegment :execrows
DELETE FROM segments WHERE id = $1;

-- name: ClearSegmentMembers :exec
DELETE FROM segment_members WHERE segment_id = $1;

-- name: MarkSegmentMaterialized :exec
UPDATE segments SET materialized_at = now() WHERE id = $1;

-- ---------- privacy requests ----------

-- name: InsertPrivacyRequest :one
INSERT INTO privacy_requests (store_id, id, customer_id, kind, status, source)
VALUES (@store_id, @id, @customer_id, @kind, @status, @source)
RETURNING *;

-- name: GetPrivacyRequest :one
SELECT * FROM privacy_requests WHERE id = $1;

-- name: ListPrivacyRequests :many
SELECT * FROM privacy_requests
WHERE (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('customer_id')::uuid IS NULL OR customer_id = sqlc.narg('customer_id'))
ORDER BY requested_at DESC LIMIT 200;

-- name: PendingPrivacyRequest :one
SELECT * FROM privacy_requests WHERE customer_id = @customer_id AND kind = @kind AND status IN ('pending', 'processing') LIMIT 1;

-- name: FinishPrivacyRequest :one
UPDATE privacy_requests SET status = @status, result = @result,
  completed_at = CASE WHEN @status IN ('completed', 'cancelled', 'failed') THEN now() END
WHERE id = @id
RETURNING *;

-- ---------- settings ----------

-- name: EnsureCustomerSettings :exec
INSERT INTO customer_settings (store_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: GetCustomerSettings :one
SELECT * FROM customer_settings WHERE store_id = $1;

-- name: UpdateCustomerSettings :one
UPDATE customer_settings SET accounts = @accounts, login_method = @login_method, version = version + 1
WHERE store_id = @store_id AND version = @version
RETURNING *;

-- ---------- storefront accounts ----------

-- name: GetCredential :one
SELECT * FROM customer_credentials WHERE customer_id = $1;

-- name: UpsertCredential :exec
INSERT INTO customer_credentials (store_id, customer_id, password_hash) VALUES (@store_id, @customer_id, @password_hash)
ON CONFLICT (store_id, customer_id) DO UPDATE SET password_hash = excluded.password_hash, updated_at = now();

-- name: DeleteCredential :exec
DELETE FROM customer_credentials WHERE customer_id = $1;

-- name: InsertOTP :one
INSERT INTO customer_otp_challenges (store_id, id, email, code_hash, expires_at)
VALUES (@store_id, @id, @email, @code_hash, @expires_at)
RETURNING *;

-- name: LatestOTP :one
SELECT * FROM customer_otp_challenges WHERE email = $1 AND consumed_at IS NULL AND expires_at > now()
ORDER BY created_at DESC LIMIT 1;

-- name: RecentOTPCount :one
SELECT count(*) FROM customer_otp_challenges WHERE email = $1 AND created_at > now() - interval '1 hour';

-- name: BumpOTPAttempts :one
UPDATE customer_otp_challenges SET attempts = attempts + 1 WHERE id = $1 RETURNING attempts;

-- name: ConsumeOTP :execrows
UPDATE customer_otp_challenges SET consumed_at = now() WHERE id = $1 AND consumed_at IS NULL;

-- name: InsertSession :one
INSERT INTO customer_sessions (store_id, id, customer_id, token_hash, ip, user_agent, expires_at)
VALUES (@store_id, @id, @customer_id, @token_hash, @ip, @user_agent, @expires_at)
RETURNING *;

-- name: SessionByToken :one
SELECT s.* FROM customer_sessions s
JOIN customers c ON c.store_id = s.store_id AND c.id = s.customer_id
WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now()
  AND c.deleted_at IS NULL AND c.state IN ('enabled', 'invited');

-- name: TouchSession :exec
UPDATE customer_sessions SET last_seen_at = now(), expires_at = @expires_at WHERE id = @id;

-- name: RevokeSession :exec
UPDATE customer_sessions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeCustomerSessions :many
UPDATE customer_sessions SET revoked_at = now() WHERE customer_id = $1 AND revoked_at IS NULL RETURNING token_hash;

-- name: InsertToken :one
INSERT INTO customer_tokens (store_id, id, customer_id, purpose, token_hash, expires_at)
VALUES (@store_id, @id, @customer_id, @purpose, @token_hash, @expires_at)
RETURNING *;

-- name: TokenByHash :one
SELECT * FROM customer_tokens WHERE token_hash = @token_hash AND purpose = @purpose AND used_at IS NULL AND expires_at > now();

-- name: UseToken :execrows
UPDATE customer_tokens SET used_at = now() WHERE id = $1 AND used_at IS NULL;

-- name: ExpireTokens :exec
UPDATE customer_tokens SET used_at = now() WHERE customer_id = @customer_id AND purpose = @purpose AND used_at IS NULL;

-- ---------- platform sweeps (sooquna_platform pool) ----------

-- name: DeleteExpiredOTPs :execrows
DELETE FROM customer_otp_challenges WHERE expires_at < now() - interval '1 day';

-- name: DeleteExpiredSessions :execrows
DELETE FROM customer_sessions WHERE expires_at < now() - interval '30 days' OR revoked_at < now() - interval '30 days';

-- name: SegmentsToMaterialize :many
SELECT store_id, id FROM segments WHERE last_count IS NULL OR last_count >= @threshold::int OR last_computed_at < now() - interval '1 day';

-- name: CustomerHasAccount :one
-- An account exists once the customer set a password or ever signed in
-- (passwordless stores have no password).
SELECT (EXISTS (SELECT 1 FROM customer_credentials cc WHERE cc.customer_id = $1)
    OR EXISTS (SELECT 1 FROM customer_sessions cs WHERE cs.customer_id = $1))::boolean AS has_account;
