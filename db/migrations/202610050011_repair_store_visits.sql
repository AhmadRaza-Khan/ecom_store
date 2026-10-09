-- Repair: user_store_visits and store_members_user_idx were added to 0007
-- after it had been applied to existing local databases. Idempotent, so it
-- is a no-op where 0007 already created them.

-- +goose Up
CREATE INDEX IF NOT EXISTS store_members_user_idx ON store_members (user_id);

CREATE TABLE IF NOT EXISTS user_store_visits (
  user_id        uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  store_id       uuid NOT NULL REFERENCES stores (id),
  last_opened_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, store_id)
);
REVOKE ALL ON user_store_visits FROM sooquna_app, sooquna_readonly;

-- +goose Down
-- Nothing: 0007 owns these objects.
SELECT 1;
