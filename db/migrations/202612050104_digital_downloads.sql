-- +goose Up
-- Digital products (specs 13 §5, 24): files attached to a product, and a
-- download per file for each order line, under the order's status page
-- (/orders/{token}/downloads/{id}), limited in count and time. Downloads
-- open once the order is paid.

CREATE TABLE product_files (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  product_id    uuid NOT NULL,
  asset_id      uuid NOT NULL,
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  max_downloads integer NOT NULL DEFAULT 5 CHECK (max_downloads BETWEEN 0 AND 1000),  -- 0: no limit
  expires_days  integer NOT NULL DEFAULT 30 CHECK (expires_days BETWEEN 0 AND 3650),  -- 0: never (counted from payment)
  position      integer NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, asset_id) REFERENCES assets (store_id, id)
);
CREATE INDEX product_files_product_idx ON product_files (store_id, product_id, position);
ALTER TABLE product_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE product_files FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON product_files
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- The file as sold: name, asset and limits are copied, so editing or removing
-- the product's file doesn't change what a past order downloads.
CREATE TABLE order_downloads (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  order_id           uuid NOT NULL,
  order_line_id      uuid NOT NULL,
  file_id            uuid,
  asset_id           uuid NOT NULL,
  name               text NOT NULL,
  max_downloads      integer NOT NULL,
  expires_days       integer NOT NULL,
  downloads          integer NOT NULL DEFAULT 0,
  expires_at         timestamptz,            -- set when the order is paid (expires_days > 0)
  last_downloaded_at timestamptz,
  created_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, order_line_id, file_id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, asset_id) REFERENCES assets (store_id, id)
);
CREATE INDEX order_downloads_order_idx ON order_downloads (store_id, order_id);
ALTER TABLE order_downloads ENABLE ROW LEVEL SECURITY;
ALTER TABLE order_downloads FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON order_downloads
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE order_downloads;
DROP TABLE product_files;
