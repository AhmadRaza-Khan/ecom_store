-- Notifications (specs 23): message log, suppressions, in-app notifications,
-- per-type settings and per-user preferences. Templates customisation (Liquid)
-- arrives with module 18; until then platform defaults are rendered in Go.

-- +goose Up
CREATE TYPE message_status AS ENUM ('queued', 'sent', 'delivered', 'bounced', 'complained', 'failed', 'suppressed');

-- Bodies are never stored (privacy); the log records what was sent and its fate.
CREATE TABLE messages (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  type          text NOT NULL,
  channel       text NOT NULL DEFAULT 'email' CHECK (channel IN ('email', 'whatsapp', 'sms')),
  recipient     text NOT NULL,
  locale        text NOT NULL,
  subject       text NOT NULL DEFAULT '',
  provider      text NOT NULL DEFAULT '',
  provider_id   text,
  status        message_status NOT NULL DEFAULT 'queued',
  error         text,
  related_type  text NOT NULL DEFAULT '',
  related_id    text NOT NULL DEFAULT '',
  event_id      text NOT NULL,          -- idempotency: never send the same event twice
  created_at    timestamptz NOT NULL DEFAULT now(),
  sent_at       timestamptz,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, event_id, type, recipient)
);
CREATE INDEX messages_store_created_idx ON messages (store_id, created_at DESC);
CREATE INDEX messages_related_idx ON messages (store_id, related_type, related_id);
CREATE INDEX messages_provider_idx ON messages (provider_id) WHERE provider_id IS NOT NULL;

-- store_id NULL = global (spam complaints suppress across all stores).
CREATE TABLE suppressions (
  id         uuid PRIMARY KEY,
  store_id   uuid,
  address    citext NOT NULL,
  reason     text NOT NULL CHECK (reason IN ('hard_bounce', 'complaint', 'manual', 'unsubscribed')),
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX suppressions_store_addr_idx ON suppressions (coalesce(store_id, '00000000-0000-0000-0000-000000000000'::uuid), address);

CREATE TABLE notification_settings (
  store_id   uuid NOT NULL,
  type       text NOT NULL,
  channel    text NOT NULL DEFAULT 'email',
  enabled    boolean NOT NULL DEFAULT true,
  recipients jsonb NOT NULL DEFAULT '[]',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, type, channel)
);

CREATE TABLE admin_notifications (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  user_id    uuid,                    -- NULL: every eligible staff member
  type       text NOT NULL,
  title      text NOT NULL,
  body       text NOT NULL DEFAULT '',
  link       text NOT NULL DEFAULT '',
  severity   text NOT NULL DEFAULT 'info' CHECK (severity IN ('info', 'success', 'warning', 'critical')),
  permission text NOT NULL DEFAULT '', -- only staff holding it see the notification
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX admin_notifications_feed_idx ON admin_notifications (store_id, created_at DESC);

CREATE TABLE admin_notification_reads (
  store_id        uuid NOT NULL,
  notification_id uuid NOT NULL,
  user_id         uuid NOT NULL,
  read_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, notification_id, user_id),
  FOREIGN KEY (store_id, notification_id) REFERENCES admin_notifications (store_id, id) ON DELETE CASCADE
);

CREATE TABLE user_notification_prefs (
  store_id uuid NOT NULL,
  user_id  uuid NOT NULL,
  type     text NOT NULL,
  email    boolean NOT NULL DEFAULT true,
  in_app   boolean NOT NULL DEFAULT true,
  push     boolean NOT NULL DEFAULT false,
  PRIMARY KEY (store_id, user_id, type)
);

ALTER TABLE messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE messages FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON messages
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE notification_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE notification_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON notification_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE admin_notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE admin_notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON admin_notifications
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE admin_notification_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE admin_notification_reads FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON admin_notification_reads
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE user_notification_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE user_notification_prefs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON user_notification_prefs
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
-- Suppressions mix store and global rows: platform-managed, not RLS'd.
REVOKE ALL ON suppressions FROM sooquna_app, sooquna_readonly;

-- Provider webhooks don't know the store: find a message by provider id only.
-- +goose StatementBegin
CREATE FUNCTION message_by_provider_id(p_provider_id text) RETURNS TABLE (store_id uuid, id uuid, recipient text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, id, recipient FROM messages WHERE provider_id = p_provider_id LIMIT 1;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION message_by_provider_id(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION message_by_provider_id(text) TO sooquna_app, sooquna_platform;

-- +goose Down
DROP FUNCTION message_by_provider_id(text);
DROP TABLE user_notification_prefs;
DROP TABLE admin_notification_reads;
DROP TABLE admin_notifications;
DROP TABLE notification_settings;
DROP TABLE suppressions;
DROP TABLE messages;
DROP TYPE message_status;
