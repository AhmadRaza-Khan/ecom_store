-- Social commerce channels (specs-v2/63): the store's catalog pushed to
-- Meta (Facebook and Instagram Shops) and Google (Merchant Center: free
-- listings and Shopping ads) through their APIs, on the connections and
-- listings of module 62. TikTok and Snapchat catalogs keep the scheduled
-- feeds of module 27 until their partner apps are open to us. Problems
-- each channel finds with a product (missing barcode, image too small, a
-- policy refusal) are kept as issues until they're fixed.

-- +goose Up
ALTER TABLE channel_connections DROP CONSTRAINT channel_connections_channel_check;
ALTER TABLE channel_connections ADD CONSTRAINT channel_connections_channel_check
  CHECK (channel IN ('amazon', 'noon', 'meta', 'google', 'tiktok', 'snapchat')) NOT VALID;
ALTER TABLE channel_connections VALIDATE CONSTRAINT channel_connections_channel_check;
ALTER TABLE channel_connections ADD COLUMN last_status_at timestamptz;

CREATE TABLE channel_sync_issues (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  connection_id uuid NOT NULL,
  variant_id    uuid NOT NULL,
  code          text NOT NULL CHECK (length(code) BETWEEN 1 AND 200),
  message       text NOT NULL DEFAULT '',
  severity      text NOT NULL DEFAULT 'error' CHECK (severity IN ('error', 'warning', 'info')),
  attribute     text NOT NULL DEFAULT '',
  first_seen_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at  timestamptz NOT NULL DEFAULT now(),
  resolved_at   timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, connection_id) REFERENCES channel_connections (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX channel_sync_issues_open_idx ON channel_sync_issues (store_id, connection_id, variant_id, code) WHERE resolved_at IS NULL;
CREATE INDEX channel_sync_issues_list_idx ON channel_sync_issues (store_id, connection_id, severity) WHERE resolved_at IS NULL;

ALTER TABLE channel_sync_issues ENABLE ROW LEVEL SECURITY;
ALTER TABLE channel_sync_issues FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON channel_sync_issues
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE channel_sync_issues;
ALTER TABLE channel_connections DROP COLUMN last_status_at;
DELETE FROM channel_connections WHERE channel NOT IN ('amazon', 'noon');
ALTER TABLE channel_connections DROP CONSTRAINT channel_connections_channel_check;
ALTER TABLE channel_connections ADD CONSTRAINT channel_connections_channel_check CHECK (channel IN ('amazon', 'noon'));
