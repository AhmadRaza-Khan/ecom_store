-- WhatsApp notifications (specs 23, 39): each store connects its own
-- WhatsApp Business number through Meta's Cloud API. Business-initiated
-- messages use templates Meta approves; we submit ours per store.

-- +goose Up
CREATE TABLE whatsapp_settings (
  store_id         uuid PRIMARY KEY REFERENCES stores (id),
  enabled          boolean NOT NULL DEFAULT false,
  phone_number_id  text NOT NULL DEFAULT '' CHECK (phone_number_id ~ '^[0-9]{0,32}$'),
  waba_id          text NOT NULL DEFAULT '' CHECK (waba_id ~ '^[0-9]{0,32}$'),
  display_phone    text NOT NULL DEFAULT '',  -- as Meta reports it
  verified_name    text NOT NULL DEFAULT '',
  credentials      bytea,                     -- keyring-encrypted {access_token, app_secret}
  verify_token     text NOT NULL DEFAULT '',  -- webhook subscription check
  templates        jsonb NOT NULL DEFAULT '{}', -- {type: {name, status, languages: {en: status}}}
  status           text NOT NULL DEFAULT 'disconnected' CHECK (status IN ('disconnected', 'connected', 'error')),
  last_error       text NOT NULL DEFAULT '',
  connected_at     timestamptz,
  updated_at       timestamptz NOT NULL DEFAULT now(),
  version          integer NOT NULL DEFAULT 1
);
CREATE TRIGGER whatsapp_settings_set_updated_at BEFORE UPDATE ON whatsapp_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();
ALTER TABLE whatsapp_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE whatsapp_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON whatsapp_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- WhatsApp reports "read" too.
ALTER TYPE message_status ADD VALUE IF NOT EXISTS 'read';

-- +goose Down
DROP TABLE whatsapp_settings;
