-- +goose Up
-- The store's WhatsApp number health (specs-v2/58, 31): Meta's quality
-- rating and daily messaging limit, checked daily and from Meta's
-- webhooks, so the merchant hears when Meta throttles or flags the number.

ALTER TABLE whatsapp_settings ADD COLUMN quality_rating text NOT NULL DEFAULT ''
  CHECK (quality_rating IN ('', 'GREEN', 'YELLOW', 'RED', 'UNKNOWN'));
ALTER TABLE whatsapp_settings ADD COLUMN messaging_limit text NOT NULL DEFAULT '' CHECK (length(messaging_limit) <= 32);
ALTER TABLE whatsapp_settings ADD COLUMN quality_checked_at timestamptz;

-- +goose Down
ALTER TABLE whatsapp_settings DROP COLUMN quality_checked_at;
ALTER TABLE whatsapp_settings DROP COLUMN messaging_limit;
ALTER TABLE whatsapp_settings DROP COLUMN quality_rating;
