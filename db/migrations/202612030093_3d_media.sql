-- 3D models and AR (specs-v2/68): what the model pipeline learned about a
-- GLB (size, vertices, real-world dimensions, validation), and a product
-- media's other sources (the merchant's own USDZ for iOS Quick Look).

-- +goose Up
CREATE TABLE model_metadata (
  store_id          uuid NOT NULL,
  asset_id          uuid NOT NULL,
  vertices          bigint NOT NULL DEFAULT 0,
  triangles         bigint NOT NULL DEFAULT 0,
  file_size         bigint NOT NULL,          -- the GLB as uploaded
  optimized_size    bigint,                   -- the GLB served, when the optimizer made it smaller
  dimensions        jsonb,                    -- {"x":0.42,"y":1.1,"z":0.3} in metres (glTF units)
  has_usdz          boolean NOT NULL DEFAULT false,
  validation_report jsonb NOT NULL DEFAULT '{}',
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, asset_id),
  FOREIGN KEY (store_id, asset_id) REFERENCES assets (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER model_metadata_set_updated_at BEFORE UPDATE ON model_metadata FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- {"usdz_asset_id": "..."}: a USDZ the merchant uploaded for a 3D model.
ALTER TABLE product_media ADD COLUMN sources jsonb NOT NULL DEFAULT '{}';

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['model_metadata']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE product_media DROP COLUMN sources;
DROP TABLE model_metadata;
