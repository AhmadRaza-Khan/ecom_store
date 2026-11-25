-- +goose Up
-- WhatsApp broadcasts (specs-v2/58 g): messages to customers who agreed to
-- WhatsApp marketing, sent as the store's own Meta-approved marketing
-- templates. Consent is kept like email and SMS (10 §5): current state on
-- the customer, history in customer_marketing_consents.

ALTER TABLE customers ADD COLUMN whatsapp_marketing_state text NOT NULL DEFAULT 'not_subscribed'
  CHECK (whatsapp_marketing_state IN ('not_subscribed', 'pending', 'subscribed', 'unsubscribed'));
ALTER TABLE customers ADD COLUMN whatsapp_consent_updated_at timestamptz;
-- A customer can unsubscribe by replying STOP on WhatsApp.
ALTER TABLE customer_marketing_consents DROP CONSTRAINT customer_marketing_consents_source_check;
ALTER TABLE customer_marketing_consents ADD CONSTRAINT customer_marketing_consents_source_check
  CHECK (source IN ('checkout', 'account', 'admin', 'import', 'form', 'merge', 'api', 'whatsapp')) NOT VALID;
ALTER TABLE customer_marketing_consents VALIDATE CONSTRAINT customer_marketing_consents_source_check;
CREATE INDEX customers_whatsapp_marketing_idx ON customers (store_id) WHERE whatsapp_marketing_state = 'subscribed' AND phone IS NOT NULL;

CREATE TABLE whatsapp_broadcasts (
  store_id            uuid NOT NULL REFERENCES stores (id),
  id                  uuid NOT NULL,
  name                text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  locale              text NOT NULL DEFAULT 'en' CHECK (locale ~ '^[a-z]{2}$'),
  body                text NOT NULL DEFAULT '' CHECK (length(body) <= 1024),
  button_text         text NOT NULL DEFAULT '' CHECK (length(button_text) <= 25),
  button_path         text NOT NULL DEFAULT '' CHECK (length(button_path) <= 200),
  segment_id          uuid,                  -- NULL: every opted-in customer
  exclude_recent_days integer NOT NULL DEFAULT 0 CHECK (exclude_recent_days BETWEEN 0 AND 365),
  -- The Meta template: a new version (name suffix) after each edit, as an
  -- approved template can't change.
  template_version    integer NOT NULL DEFAULT 0,
  status              text NOT NULL DEFAULT 'draft'
                        CHECK (status IN ('draft', 'pending', 'rejected', 'approved', 'scheduled', 'sending', 'sent', 'cancelled')),
  rejected_reason     text NOT NULL DEFAULT '' CHECK (length(rejected_reason) <= 500),
  checked_at          timestamptz,           -- last approval check
  scheduled_at        timestamptz,
  sent_at             timestamptz,
  error               text NOT NULL DEFAULT '' CHECK (length(error) <= 500),
  created_by          text NOT NULL DEFAULT '',
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  version             integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX whatsapp_broadcasts_list_idx ON whatsapp_broadcasts (store_id, created_at DESC);
CREATE INDEX whatsapp_broadcasts_due_idx ON whatsapp_broadcasts (scheduled_at) WHERE status = 'scheduled';
CREATE INDEX whatsapp_broadcasts_pending_idx ON whatsapp_broadcasts (checked_at) WHERE status = 'pending';
CREATE TRIGGER whatsapp_broadcasts_set_updated_at BEFORE UPDATE ON whatsapp_broadcasts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE whatsapp_broadcast_messages (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  broadcast_id uuid NOT NULL,
  customer_id  uuid NOT NULL,
  phone        text NOT NULL CHECK (phone ~ '^\+[1-9][0-9]{6,14}$'),
  first_name   text NOT NULL DEFAULT '',
  status       text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'sent', 'delivered', 'read', 'failed')),
  provider_id  text,
  error        text NOT NULL DEFAULT '' CHECK (length(error) <= 500),
  sent_at      timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, broadcast_id) REFERENCES whatsapp_broadcasts (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX whatsapp_broadcast_messages_customer_idx ON whatsapp_broadcast_messages (store_id, broadcast_id, customer_id);
CREATE INDEX whatsapp_broadcast_messages_queue_idx ON whatsapp_broadcast_messages (store_id, broadcast_id) WHERE status = 'queued';
CREATE INDEX whatsapp_broadcast_messages_provider_idx ON whatsapp_broadcast_messages (store_id, provider_id) WHERE provider_id IS NOT NULL;

ALTER TABLE whatsapp_broadcasts ENABLE ROW LEVEL SECURITY;
ALTER TABLE whatsapp_broadcasts FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON whatsapp_broadcasts
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE whatsapp_broadcast_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE whatsapp_broadcast_messages FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON whatsapp_broadcast_messages
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE whatsapp_broadcast_messages;
DROP TABLE whatsapp_broadcasts;
DROP INDEX customers_whatsapp_marketing_idx;
DELETE FROM customer_marketing_consents WHERE source = 'whatsapp';
ALTER TABLE customer_marketing_consents DROP CONSTRAINT customer_marketing_consents_source_check;
ALTER TABLE customer_marketing_consents ADD CONSTRAINT customer_marketing_consents_source_check
  CHECK (source IN ('checkout', 'account', 'admin', 'import', 'form', 'merge', 'api'));
ALTER TABLE customers DROP COLUMN whatsapp_consent_updated_at;
ALTER TABLE customers DROP COLUMN whatsapp_marketing_state;
