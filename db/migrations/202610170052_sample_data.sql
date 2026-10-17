-- Sample data (specs 32): what the store wizard's "Start with sample
-- products" and the developer seeder add, removable in one click.
-- seed_records is the source of truth for what was seeded (merchants could
-- remove tags); is_sample drives the "Sample" badge and keeps sample rows
-- out of reports, emails, webhooks, invoices and marketing.

-- +goose Up
CREATE TABLE seed_batches (
  store_id    uuid NOT NULL REFERENCES stores(id),
  id          uuid NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('merchant', 'developer', 'load_test')),
  industry    text NOT NULL,
  status      text NOT NULL DEFAULT 'seeding' CHECK (status IN ('seeding', 'ready', 'failed', 'removing', 'removed')),
  counts      jsonb NOT NULL DEFAULT '{}',
  kept        jsonb NOT NULL DEFAULT '{}', -- edited items kept on removal, by resource type
  error       text,
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  removed_at  timestamptz,
  version     int NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
-- At most one batch a store is seeding or showing at a time.
CREATE UNIQUE INDEX seed_batches_live_idx ON seed_batches (store_id) WHERE status IN ('seeding', 'ready', 'removing');

-- version_at_seed: the resource's version when seeding finished; a higher
-- version later means the merchant edited it.
CREATE TABLE seed_records (
  store_id        uuid NOT NULL,
  batch_id        uuid NOT NULL,
  resource_type   text NOT NULL,
  resource_id     uuid NOT NULL,
  version_at_seed int,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, resource_type, resource_id),
  FOREIGN KEY (store_id, batch_id) REFERENCES seed_batches (store_id, id) ON DELETE CASCADE
);
CREATE INDEX seed_records_batch_idx ON seed_records (store_id, batch_id, resource_type);

ALTER TABLE products ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE customers ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE orders ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE collections ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE pages ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE articles ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
ALTER TABLE discounts ADD COLUMN is_sample boolean NOT NULL DEFAULT false;
CREATE INDEX products_sample_idx ON products (store_id) WHERE is_sample;
CREATE INDEX customers_sample_idx ON customers (store_id) WHERE is_sample;
CREATE INDEX orders_sample_idx ON orders (store_id) WHERE is_sample;

-- Sample orders are their own source (never "web": reports and the
-- dashboard tell them apart).
ALTER TABLE orders DROP CONSTRAINT orders_source_check;
ALTER TABLE orders ADD CONSTRAINT orders_source_check CHECK (source IN ('web', 'draft', 'api', 'pos', 'sample'));

-- "Show sample data in reports" (off: reports leave sample orders out).
ALTER TABLE store_settings ADD COLUMN sample_in_reports boolean NOT NULL DEFAULT false;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['seed_batches', 'seed_records']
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
DROP TABLE seed_records;
DROP TABLE seed_batches;
ALTER TABLE store_settings DROP COLUMN sample_in_reports;
ALTER TABLE orders DROP CONSTRAINT orders_source_check;
ALTER TABLE orders ADD CONSTRAINT orders_source_check CHECK (source IN ('web', 'draft', 'api', 'pos'));
ALTER TABLE discounts DROP COLUMN is_sample;
ALTER TABLE articles DROP COLUMN is_sample;
ALTER TABLE pages DROP COLUMN is_sample;
ALTER TABLE collections DROP COLUMN is_sample;
ALTER TABLE orders DROP COLUMN is_sample;
ALTER TABLE customers DROP COLUMN is_sample;
ALTER TABLE products DROP COLUMN is_sample;
