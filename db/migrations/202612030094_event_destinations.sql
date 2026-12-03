-- Event destinations (specs-v2/67): webhooks delivered into a subscriber's
-- Amazon EventBridge bus or Google Cloud Pub/Sub topic, besides HTTPS.

-- +goose Up
ALTER TABLE webhook_subscriptions DROP CONSTRAINT webhook_subscriptions_endpoint_check;
ALTER TABLE webhook_subscriptions
  ADD COLUMN destination_type text NOT NULL DEFAULT 'https' CHECK (destination_type IN ('https', 'eventbridge', 'pubsub')),
  ADD COLUMN destination_config_enc bytea,  -- {"role_arn": …} sealed with the subscription id
  ADD CONSTRAINT webhook_subscriptions_endpoint_check CHECK (length(endpoint) <= 2048 AND CASE destination_type
    WHEN 'https' THEN endpoint ~ '^https://'
    WHEN 'eventbridge' THEN endpoint ~ '^arn:aws[a-z-]*:events:'
    WHEN 'pubsub' THEN endpoint ~ '^pubsub://' END);

-- The store's AWS external id: subscribers' role trust policies name it, so
-- no other store can make us send into their account.
CREATE TABLE event_destination_settings (
  store_id        uuid PRIMARY KEY REFERENCES stores (id),
  aws_external_id text NOT NULL,
  created_at      timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE event_destination_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE event_destination_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON event_destination_settings
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Cloud destinations are an Advanced plan feature (29).
UPDATE plans SET limits = limits || jsonb_build_object('event_destinations',
  CASE WHEN coalesce(family, key) IN ('advanced', 'development') THEN 500 ELSE 0 END);

-- +goose Down
UPDATE plans SET limits = limits - 'event_destinations';
DROP TABLE event_destination_settings;
ALTER TABLE webhook_subscriptions DROP CONSTRAINT webhook_subscriptions_endpoint_check;
ALTER TABLE webhook_subscriptions DROP COLUMN destination_config_enc, DROP COLUMN destination_type;
ALTER TABLE webhook_subscriptions ADD CONSTRAINT webhook_subscriptions_endpoint_check CHECK (endpoint ~ '^https://' AND length(endpoint) <= 2048);
