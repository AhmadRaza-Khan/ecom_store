-- V2 groundwork (specs-v2/00 §4): columns the wave 2+ modules write, added now
-- so they arrive without migrating live order data. Nothing reads or writes
-- them yet; every one is nullable with no default (no table rewrite), and the
-- order source rule only widens, so running stores see no change.
--
--   cart_lines.selling_plan_id   subscriptions (41) and pre-orders (52) sold
--                                on a selling plan; the plans table comes with
--                                those modules, and the foreign key with it.
--   order_lines.selling_plan     the plan as sold (a snapshot, like title/price).
--   order_lines.parent_line_id   bundle components point at the bundle line (51).
--   products.combined_listing_role  combined listings (64): parent or child.
--   orders.source                adds app (43), marketplace_<channel> (62:
--                                marketplace_noon, marketplace_amazon_ae…) and
--                                social_<channel> (63: social_meta, social_tiktok…).

-- +goose Up
ALTER TABLE cart_lines ADD COLUMN selling_plan_id uuid;

ALTER TABLE order_lines ADD COLUMN selling_plan jsonb CHECK (selling_plan IS NULL OR jsonb_typeof(selling_plan) = 'object');
ALTER TABLE order_lines ADD COLUMN parent_line_id uuid;
ALTER TABLE order_lines ADD CONSTRAINT order_lines_parent_fk
  FOREIGN KEY (store_id, parent_line_id) REFERENCES order_lines (store_id, id) ON DELETE CASCADE;
CREATE INDEX order_lines_parent_idx ON order_lines (store_id, parent_line_id) WHERE parent_line_id IS NOT NULL;

ALTER TABLE products ADD COLUMN combined_listing_role text CHECK (combined_listing_role IN ('parent', 'child'));

-- Wider than before, so every existing order satisfies it: added NOT VALID
-- (no scan while locked), then validated.
ALTER TABLE orders DROP CONSTRAINT orders_source_check;
ALTER TABLE orders ADD CONSTRAINT orders_source_check CHECK (
  source IN ('web', 'draft', 'api', 'pos', 'sample', 'app')
  OR source ~ '^(marketplace|social)_[a-z0-9_]{2,30}$') NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_source_check;

-- +goose Down
ALTER TABLE orders DROP CONSTRAINT orders_source_check;
ALTER TABLE orders ADD CONSTRAINT orders_source_check CHECK (source IN ('web', 'draft', 'api', 'pos', 'sample'));
ALTER TABLE products DROP COLUMN combined_listing_role;
DROP INDEX order_lines_parent_idx;
ALTER TABLE order_lines DROP CONSTRAINT order_lines_parent_fk;
ALTER TABLE order_lines DROP COLUMN parent_line_id;
ALTER TABLE order_lines DROP COLUMN selling_plan;
ALTER TABLE cart_lines DROP COLUMN selling_plan_id;
