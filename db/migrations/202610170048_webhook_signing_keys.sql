-- The store's webhook signing key (specs 30 §3): one per store, shown in
-- Settings › Notifications under the webhooks it signs, rotatable. Replaces
-- the per-subscription copies (nothing was released with them).

-- +goose Up
CREATE TABLE webhook_signing_keys (
  store_id   uuid PRIMARY KEY REFERENCES stores (id),
  secret_enc bytea NOT NULL,              -- sealed with the store id
  created_at timestamptz NOT NULL DEFAULT now(),
  rotated_at timestamptz
);
ALTER TABLE webhook_signing_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE webhook_signing_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON webhook_signing_keys
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

ALTER TABLE webhook_subscriptions DROP COLUMN secret_enc;

-- +goose Down
ALTER TABLE webhook_subscriptions ADD COLUMN secret_enc bytea;
DROP TABLE webhook_signing_keys;
