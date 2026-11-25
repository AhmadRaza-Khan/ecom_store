-- +goose Up
-- Sign in with a code sent on WhatsApp (specs 10 §4, specs-v2/58 OTP): a
-- sign-in challenge is for an email or for a phone number.

ALTER TABLE customer_otp_challenges ALTER COLUMN email DROP NOT NULL;
ALTER TABLE customer_otp_challenges ADD COLUMN phone text CHECK (phone IS NULL OR phone ~ '^\+[1-9][0-9]{6,14}$');
ALTER TABLE customer_otp_challenges ADD CONSTRAINT customer_otp_challenges_target_check CHECK ((email IS NULL) <> (phone IS NULL)) NOT VALID;
ALTER TABLE customer_otp_challenges VALIDATE CONSTRAINT customer_otp_challenges_target_check;
CREATE INDEX customer_otp_challenges_phone_idx ON customer_otp_challenges (store_id, phone, created_at DESC) WHERE phone IS NOT NULL;

-- +goose Down
DROP INDEX customer_otp_challenges_phone_idx;
DELETE FROM customer_otp_challenges WHERE phone IS NOT NULL;
ALTER TABLE customer_otp_challenges DROP CONSTRAINT customer_otp_challenges_target_check;
ALTER TABLE customer_otp_challenges DROP COLUMN phone;
ALTER TABLE customer_otp_challenges ALTER COLUMN email SET NOT NULL;
