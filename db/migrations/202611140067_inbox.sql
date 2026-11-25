-- +goose Up
-- WhatsApp shared inbox (specs-v2/58 §2d, §4): customer conversations on the
-- store's own WhatsApp number, answered by staff from the admin.

CREATE TABLE conversations (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  channel            text NOT NULL DEFAULT 'whatsapp' CHECK (channel IN ('whatsapp')),
  contact_phone      text NOT NULL CHECK (contact_phone ~ '^\+[1-9][0-9]{6,14}$'), -- E.164
  contact_name       text NOT NULL DEFAULT '' CHECK (length(contact_name) <= 200),
  customer_id        uuid,
  assigned_user_id   uuid,
  status             text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'pending', 'closed')),
  labels             text[] NOT NULL DEFAULT '{}' CHECK (cardinality(labels) <= 20),
  unread             integer NOT NULL DEFAULT 0 CHECK (unread >= 0),
  last_message_at    timestamptz NOT NULL DEFAULT now(),
  last_message_text  text NOT NULL DEFAULT '' CHECK (length(last_message_text) <= 200),
  last_inbound_at    timestamptz,
  -- WhatsApp lets a business write freely for 24 hours after the customer's
  -- last message; after that only approved templates go out.
  session_expires_at timestamptz,
  away_sent_at       timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  version            integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, channel, contact_phone),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id) ON DELETE SET NULL (customer_id)
);
CREATE INDEX conversations_inbox_idx ON conversations (store_id, status, last_message_at DESC);
CREATE INDEX conversations_assigned_idx ON conversations (store_id, assigned_user_id, last_message_at DESC) WHERE assigned_user_id IS NOT NULL;
CREATE INDEX conversations_customer_idx ON conversations (store_id, customer_id) WHERE customer_id IS NOT NULL;
CREATE TRIGGER conversations_set_updated_at BEFORE UPDATE ON conversations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Messages, partitioned monthly. direction: in (customer), out (store),
-- note (staff only, never sent).
CREATE TABLE conversation_messages (
  store_id            uuid NOT NULL,
  id                  uuid NOT NULL,
  conversation_id     uuid NOT NULL,
  direction           text NOT NULL CHECK (direction IN ('in', 'out', 'note')),
  type                text NOT NULL CHECK (type IN ('text', 'template', 'interactive', 'image', 'video', 'audio',
                        'document', 'sticker', 'order', 'location', 'reaction', 'button', 'contacts', 'unsupported')),
  body                jsonb NOT NULL DEFAULT '{}',
  text                text NOT NULL DEFAULT '' CHECK (length(text) <= 4096), -- searchable, previews
  provider_message_id text,
  status              text NOT NULL DEFAULT 'received'
                        CHECK (status IN ('received', 'queued', 'sent', 'delivered', 'read', 'failed', 'note')),
  error               text NOT NULL DEFAULT '',
  sent_by_user_id     uuid,
  client_id           text CHECK (client_id IS NULL OR length(client_id) <= 64),
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, created_at, id)
) PARTITION BY RANGE (created_at);
CREATE INDEX conversation_messages_conv_idx ON conversation_messages (store_id, conversation_id, created_at DESC);
CREATE INDEX conversation_messages_provider_idx ON conversation_messages (store_id, provider_message_id) WHERE provider_message_id IS NOT NULL;

-- A staff reply's client id: the same send twice (double click, retry,
-- two tabs) makes one message.
CREATE TABLE inbox_send_keys (
  store_id   uuid NOT NULL REFERENCES stores (id),
  client_id  text NOT NULL CHECK (length(client_id) BETWEEN 8 AND 64),
  message_id uuid NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, client_id)
);

-- Inbound WhatsApp message ids already stored (Meta retries webhooks).
CREATE TABLE inbox_inbound_keys (
  store_id            uuid NOT NULL REFERENCES stores (id),
  provider_message_id text NOT NULL CHECK (length(provider_message_id) <= 128),
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, provider_message_id)
);

CREATE TABLE inbox_quick_replies (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  shortcut   text NOT NULL CHECK (shortcut ~ '^[a-z0-9_-]{1,32}$'),
  body       text NOT NULL CHECK (length(body) BETWEEN 1 AND 1024),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, shortcut)
);
CREATE TRIGGER inbox_quick_replies_set_updated_at BEFORE UPDATE ON inbox_quick_replies FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Business hours and the away message (store time zone).
CREATE TABLE inbox_settings (
  store_id       uuid PRIMARY KEY REFERENCES stores (id),
  away_enabled   boolean NOT NULL DEFAULT false,
  away_message   text NOT NULL DEFAULT '' CHECK (length(away_message) <= 1024),
  business_hours jsonb NOT NULL DEFAULT '{}', -- {"mon": ["09:00","18:00"], ...}; missing day: closed
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1
);
CREATE TRIGGER inbox_settings_set_updated_at BEFORE UPDATE ON inbox_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversations FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON conversations
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE conversation_messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversation_messages FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON conversation_messages
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE inbox_send_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE inbox_send_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON inbox_send_keys
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE inbox_inbound_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE inbox_inbound_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON inbox_inbound_keys
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE inbox_quick_replies ENABLE ROW LEVEL SECURITY;
ALTER TABLE inbox_quick_replies FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON inbox_quick_replies
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE inbox_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE inbox_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON inbox_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Monthly partitions for messages, kept by the inbox maintenance job.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION ensure_monthly_partitions(p_table text, from_month date, months int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  m date;
  part text;
BEGIN
  IF p_table NOT IN ('audit_events', 'platform_audit_events', 'inventory_adjustments', 'conversation_messages') THEN
    RAISE EXCEPTION 'table % is not managed', p_table;
  END IF;
  FOR i IN 0 .. months - 1 LOOP
    m := date_trunc('month', from_month)::date + make_interval(months => i);
    part := p_table || '_' || to_char(m, 'YYYYMM');
    IF to_regclass(part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
                     part, p_table, m, (m + interval '1 month')::date);
      EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
    END IF;
  END LOOP;
END;
$$;
-- +goose StatementEnd
SELECT ensure_monthly_partitions('conversation_messages', (now() - interval '1 month')::date, 4);

-- +goose Down
DROP TABLE inbox_settings;
DROP TABLE inbox_quick_replies;
DROP TABLE inbox_inbound_keys;
DROP TABLE inbox_send_keys;
DROP TABLE conversation_messages;
DROP TABLE conversations;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION ensure_monthly_partitions(p_table text, from_month date, months int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  m date;
  part text;
BEGIN
  IF p_table NOT IN ('audit_events', 'platform_audit_events', 'inventory_adjustments') THEN
    RAISE EXCEPTION 'table % is not managed', p_table;
  END IF;
  FOR i IN 0 .. months - 1 LOOP
    m := date_trunc('month', from_month)::date + make_interval(months => i);
    part := p_table || '_' || to_char(m, 'YYYYMM');
    IF to_regclass(part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
                     part, p_table, m, (m + interval '1 month')::date);
      EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
    END IF;
  END LOOP;
END;
$$;
-- +goose StatementEnd
