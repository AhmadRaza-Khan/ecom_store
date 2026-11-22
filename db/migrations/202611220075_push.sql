-- +goose Up
-- Push notifications to staff devices (specs-v2/44, 23 §6): the installed
-- admin (Web Push, VAPID) and the Sooquna merchant app (Expo push). A device
-- subscribes per store, for the signed-in staff member.

CREATE TABLE push_subscriptions (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  user_id      uuid NOT NULL,
  platform     text NOT NULL CHECK (platform IN ('web', 'ios', 'android')),
  provider     text NOT NULL CHECK (provider IN ('webpush', 'expo')),
  endpoint     text NOT NULL CHECK (length(endpoint) BETWEEN 1 AND 1024), -- the push service URL, or the Expo push token
  p256dh       text NOT NULL DEFAULT '' CHECK (length(p256dh) <= 200),      -- Web Push keys
  auth         text NOT NULL DEFAULT '' CHECK (length(auth) <= 100),
  app_version  text NOT NULL DEFAULT '' CHECK (length(app_version) <= 32),
  device_name  text NOT NULL DEFAULT '' CHECK (length(device_name) <= 120),
  failures     integer NOT NULL DEFAULT 0,
  last_used_at timestamptz,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX push_subscriptions_endpoint_idx ON push_subscriptions (store_id, endpoint);
CREATE INDEX push_subscriptions_user_idx ON push_subscriptions (store_id, user_id);

ALTER TABLE push_subscriptions ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_subscriptions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON push_subscriptions
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Merchant app releases (global): the oldest version still allowed per
-- platform forces an update (a kill switch for a broken release).
CREATE TABLE mobile_app_versions (
  platform      text NOT NULL CHECK (platform IN ('ios', 'android')),
  version       text NOT NULL CHECK (version ~ '^[0-9]+\.[0-9]+\.[0-9]+$'),
  min_supported boolean NOT NULL DEFAULT false, -- this version and newer are allowed
  released_at   timestamptz NOT NULL DEFAULT now(),
  notes         text NOT NULL DEFAULT '' CHECK (length(notes) <= 2000),
  PRIMARY KEY (platform, version)
);
REVOKE INSERT, UPDATE, DELETE ON mobile_app_versions FROM sooquna_app;

-- +goose Down
DROP TABLE mobile_app_versions;
DROP TABLE push_subscriptions;
