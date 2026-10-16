-- Wishlist (specs 39, store feature "wishlist"): products a signed-in
-- customer saved. Guests keep theirs in the browser until they sign in.

-- +goose Up
CREATE TABLE wishlist_items (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  customer_id uuid NOT NULL,
  product_id  uuid NOT NULL,
  variant_id  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, customer_id, product_id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE INDEX wishlist_items_product_idx ON wishlist_items (store_id, product_id);
ALTER TABLE wishlist_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE wishlist_items FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON wishlist_items
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE wishlist_items;
