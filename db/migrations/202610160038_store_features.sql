-- Store features (specs 39 §1): the built-in capabilities a merchant
-- switches on in admin instead of installing apps. The capability list lives
-- in code (internal/features); a row exists once a store changes a default.

-- +goose Up
CREATE TABLE store_features (
  store_id      uuid NOT NULL REFERENCES stores (id),
  key           text NOT NULL CHECK (key ~ '^[a-z][a-z0-9_]{1,40}$'),
  enabled       boolean NOT NULL,
  settings      jsonb NOT NULL DEFAULT '{}',   -- the capability's own options, validated in code
  locked        boolean NOT NULL DEFAULT false, -- platform staff switched it off for this store
  locked_reason text NOT NULL DEFAULT '',
  updated_by    text NOT NULL DEFAULT '',
  enabled_at    timestamptz,
  updated_at    timestamptz NOT NULL DEFAULT now(),
  version       integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, key)
);
CREATE TRIGGER store_features_set_updated_at BEFORE UPDATE ON store_features FOR EACH ROW EXECUTE FUNCTION set_updated_at();

ALTER TABLE store_features ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_features FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_features
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Gift cards come with paid plans from Basic up (as Shopify).
UPDATE plans SET features = features || jsonb_build_object('gift_cards', key <> 'starter');

-- +goose Down
UPDATE plans SET features = features - 'gift_cards';
DROP TABLE store_features;
