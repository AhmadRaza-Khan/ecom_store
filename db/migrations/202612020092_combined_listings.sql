-- Combined listings (specs-v2/64): separate products (each colour its own
-- product, URL, photos and description) shown as one family with a swatch
-- switcher. The parent defines the combined option and its children; it is
-- never sold itself.

-- +goose Up
CREATE TABLE combined_listings (
  store_id          uuid NOT NULL REFERENCES stores (id),
  parent_product_id uuid NOT NULL,
  option_name       text NOT NULL CHECK (length(option_name) BETWEEN 1 AND 60),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  version           integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, parent_product_id),
  FOREIGN KEY (store_id, parent_product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER combined_listings_set_updated_at BEFORE UPDATE ON combined_listings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE combined_listing_children (
  store_id          uuid NOT NULL REFERENCES stores (id),
  parent_product_id uuid NOT NULL,
  child_product_id  uuid NOT NULL,
  option_value      text NOT NULL CHECK (length(option_value) BETWEEN 1 AND 100),
  swatch_color      text CHECK (swatch_color ~ '^#[0-9a-fA-F]{6}$'),
  swatch_asset_id   uuid,
  position          integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, child_product_id),   -- a product is in one family at most
  UNIQUE (store_id, parent_product_id, option_value),
  FOREIGN KEY (store_id, parent_product_id) REFERENCES combined_listings (store_id, parent_product_id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, child_product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE INDEX combined_listing_children_parent_idx ON combined_listing_children (store_id, parent_product_id, position);

-- How collections and search show families: each child, or one card per family.
ALTER TABLE collections ADD COLUMN combined_display text NOT NULL DEFAULT 'children' CHECK (combined_display IN ('children', 'family'));
CREATE TABLE combined_listing_settings (
  store_id       uuid PRIMARY KEY REFERENCES stores (id),
  search_display text NOT NULL DEFAULT 'children' CHECK (search_display IN ('children', 'family')),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER combined_listing_settings_set_updated_at BEFORE UPDATE ON combined_listing_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['combined_listings', 'combined_listing_children', 'combined_listing_settings']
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
DROP TABLE combined_listing_settings;
ALTER TABLE collections DROP COLUMN combined_display;
DROP TABLE combined_listing_children;
DROP TABLE combined_listings;
