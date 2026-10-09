-- Catalog (specs 08): products, options, variants, media, collections,
-- publications, metafields, metaobjects, and the global product taxonomy.
-- Prices are BIGINT minor units in the store's currency (stores.currency is
-- locked after the first order), so variants carry no currency column.

-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ---------- taxonomy (global, read-only for stores) ----------
CREATE TABLE taxonomy_categories (
  id           text PRIMARY KEY,                 -- Shopify-compatible id, e.g. "aa-1-13"
  parent_id    text REFERENCES taxonomy_categories (id),
  level        smallint NOT NULL,
  position     integer NOT NULL DEFAULT 0,
  name_en      text NOT NULL,
  name_ar      text NOT NULL DEFAULT '',
  full_name_en text NOT NULL,                    -- "Apparel & Accessories > Clothing > Dresses"
  full_name_ar text NOT NULL DEFAULT ''
);
CREATE INDEX taxonomy_parent_idx ON taxonomy_categories (parent_id, position);
CREATE INDEX taxonomy_search_en_idx ON taxonomy_categories USING gin (lower(full_name_en) gin_trgm_ops);
CREATE INDEX taxonomy_search_ar_idx ON taxonomy_categories USING gin (full_name_ar gin_trgm_ops);

-- ---------- products ----------
CREATE TYPE product_status AS ENUM ('active', 'draft', 'archived', 'unlisted');

CREATE TABLE products (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  title           text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  handle          text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  body_html       text NOT NULL DEFAULT '',      -- sanitized on write
  status          product_status NOT NULL DEFAULT 'draft',
  product_type    text NOT NULL DEFAULT '',
  vendor          text NOT NULL DEFAULT '',
  category_id     text REFERENCES taxonomy_categories (id),
  template_suffix text NOT NULL DEFAULT '',
  seo_title       text NOT NULL DEFAULT '',
  seo_description text NOT NULL DEFAULT '',
  published_at    timestamptz,                   -- online store visibility
  publish_at      timestamptz,                   -- scheduled publication
  gift_card       boolean NOT NULL DEFAULT false,
  options         jsonb NOT NULL DEFAULT '[]',   -- snapshot [{name, values[]}] for fast reads
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  deleted_at      timestamptz,
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX products_handle_idx ON products (store_id, handle) WHERE deleted_at IS NULL;
CREATE INDEX products_list_idx ON products (store_id, updated_at DESC, id) WHERE deleted_at IS NULL;
CREATE INDEX products_status_idx ON products (store_id, status) WHERE deleted_at IS NULL;
CREATE INDEX products_vendor_idx ON products (store_id, vendor) WHERE deleted_at IS NULL;
CREATE INDEX products_type_idx ON products (store_id, product_type) WHERE deleted_at IS NULL;
CREATE INDEX products_title_trgm_idx ON products USING gin (lower(title) gin_trgm_ops);
CREATE INDEX products_publish_at_idx ON products (publish_at) WHERE publish_at IS NOT NULL AND deleted_at IS NULL;
CREATE TRIGGER products_set_updated_at BEFORE UPDATE ON products FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE product_tags (
  store_id   uuid NOT NULL,
  product_id uuid NOT NULL,
  tag        text NOT NULL CHECK (length(tag) BETWEEN 1 AND 255),
  PRIMARY KEY (store_id, product_id, tag),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE INDEX product_tags_tag_idx ON product_tags (store_id, lower(tag));

CREATE TABLE product_options (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  product_id uuid NOT NULL,
  position   smallint NOT NULL CHECK (position BETWEEN 1 AND 3),
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, product_id, position),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);

CREATE TABLE product_option_values (
  store_id        uuid NOT NULL,
  id              uuid NOT NULL,
  option_id       uuid NOT NULL,
  position        integer NOT NULL,
  value           text NOT NULL CHECK (length(value) BETWEEN 1 AND 255),
  swatch_color    text CHECK (swatch_color ~ '^#[0-9a-fA-F]{6}$'),
  swatch_asset_id uuid,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, option_id, value),
  FOREIGN KEY (store_id, option_id) REFERENCES product_options (store_id, id) ON DELETE CASCADE
);

CREATE TYPE inventory_policy AS ENUM ('deny', 'continue');

CREATE TABLE variants (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  product_id        uuid NOT NULL,
  title             text NOT NULL,              -- "S / Red", or "Default Title"
  option1           text,
  option2           text,
  option3           text,
  sku               text NOT NULL DEFAULT '',
  barcode           text NOT NULL DEFAULT '',
  price             bigint NOT NULL CHECK (price >= 0),
  compare_at_price  bigint CHECK (compare_at_price >= 0),
  cost              bigint CHECK (cost >= 0),
  taxable           boolean NOT NULL DEFAULT true,
  tax_code          text NOT NULL DEFAULT '',
  requires_shipping boolean NOT NULL DEFAULT true,
  weight_grams      integer NOT NULL DEFAULT 0 CHECK (weight_grams >= 0),
  weight_unit       text NOT NULL DEFAULT 'kg' CHECK (weight_unit IN ('g', 'kg', 'lb', 'oz')),
  inventory_item_id uuid,                       -- created by module 09
  inventory_policy  inventory_policy NOT NULL DEFAULT 'deny',
  image_media_id    uuid,
  position          integer NOT NULL,
  hs_code           text NOT NULL DEFAULT '',
  country_of_origin char(2),
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  version           integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX variants_options_idx ON variants (store_id, product_id, coalesce(option1, ''), coalesce(option2, ''), coalesce(option3, ''));
CREATE INDEX variants_product_idx ON variants (store_id, product_id, position);
CREATE INDEX variants_sku_idx ON variants (store_id, sku) WHERE sku <> '';
CREATE INDEX variants_barcode_idx ON variants (store_id, barcode) WHERE barcode <> '';
CREATE TRIGGER variants_set_updated_at BEFORE UPDATE ON variants FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE product_media_kind AS ENUM ('image', 'video', 'model3d', 'external_video');

CREATE TABLE product_media (
  store_id     uuid NOT NULL,
  id           uuid NOT NULL,
  product_id   uuid NOT NULL,
  asset_id     uuid,                            -- NULL for external videos
  kind         product_media_kind NOT NULL,
  external_url text,                            -- YouTube/Vimeo for external_video
  alt          text NOT NULL DEFAULT '',
  position     integer NOT NULL,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, asset_id) REFERENCES assets (store_id, id),
  CHECK ((kind = 'external_video') = (asset_id IS NULL AND external_url IS NOT NULL))
);
CREATE INDEX product_media_product_idx ON product_media (store_id, product_id, position);

-- ---------- collections ----------
CREATE TYPE collection_kind AS ENUM ('manual', 'smart');
CREATE TYPE collection_sort AS ENUM ('manual', 'best_selling', 'title_asc', 'title_desc', 'price_asc', 'price_desc', 'created_desc', 'created_asc');

CREATE TABLE collections (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  kind            collection_kind NOT NULL,
  title           text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  handle          text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  body_html       text NOT NULL DEFAULT '',
  image_asset_id  uuid,
  sort_order      collection_sort NOT NULL DEFAULT 'manual',
  rules           jsonb NOT NULL DEFAULT '[]',  -- smart: [{column, relation, condition}]
  disjunctive     boolean NOT NULL DEFAULT false, -- smart: match any (true) / all (false)
  template_suffix text NOT NULL DEFAULT '',
  seo_title       text NOT NULL DEFAULT '',
  seo_description text NOT NULL DEFAULT '',
  published_at    timestamptz,
  products_count  integer NOT NULL DEFAULT 0,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, handle),
  CHECK (kind = 'smart' OR rules = '[]'::jsonb)
);
CREATE INDEX collections_list_idx ON collections (store_id, updated_at DESC, id);
CREATE INDEX collections_smart_idx ON collections (store_id) WHERE kind = 'smart';
CREATE TRIGGER collections_set_updated_at BEFORE UPDATE ON collections FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE collection_products (
  store_id      uuid NOT NULL,
  collection_id uuid NOT NULL,
  product_id    uuid NOT NULL,
  position      integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, collection_id, product_id),
  FOREIGN KEY (store_id, collection_id) REFERENCES collections (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
CREATE INDEX collection_products_product_idx ON collection_products (store_id, product_id);
CREATE INDEX collection_products_position_idx ON collection_products (store_id, collection_id, position);

-- Sales channel publications (online_store now; pos, feeds later).
CREATE TABLE publications (
  store_id      uuid NOT NULL,
  resource_type text NOT NULL CHECK (resource_type IN ('product', 'collection')),
  resource_id   uuid NOT NULL,
  channel       text NOT NULL CHECK (channel IN ('online_store', 'pos', 'google', 'meta')),
  published_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, resource_type, resource_id, channel)
);

-- ---------- custom data ----------
CREATE TABLE metafield_definitions (
  store_id          uuid NOT NULL REFERENCES stores (id),
  id                uuid NOT NULL,
  owner_type        text NOT NULL CHECK (owner_type IN ('product', 'variant', 'collection', 'customer', 'order', 'page',
                      'blog', 'article', 'store', 'location', 'company')),
  namespace         text NOT NULL CHECK (namespace ~ '^[a-z0-9_]{2,64}$'),
  key               text NOT NULL CHECK (key ~ '^[a-z0-9_]{1,64}$'),
  name              text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  description       text NOT NULL DEFAULT '',
  type              text NOT NULL,              -- single_line_text, list.product_reference, ...
  validations       jsonb NOT NULL DEFAULT '{}',
  pinned_position   integer,
  storefront_access boolean NOT NULL DEFAULT false,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  version           integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, owner_type, namespace, key)
);
CREATE TRIGGER metafield_definitions_set_updated_at BEFORE UPDATE ON metafield_definitions FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE metafields (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  owner_type text NOT NULL,
  owner_id   uuid NOT NULL,
  namespace  text NOT NULL,
  key        text NOT NULL,
  type       text NOT NULL,
  value      jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, owner_type, owner_id, namespace, key)
);
CREATE TRIGGER metafields_set_updated_at BEFORE UPDATE ON metafields FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE metaobject_definitions (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  type               text NOT NULL CHECK (type ~ '^[a-z0-9_]{2,64}$'),
  name               text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  description        text NOT NULL DEFAULT '',
  fields             jsonb NOT NULL DEFAULT '[]', -- [{key, name, type, required, validations}]
  display_name_field text NOT NULL DEFAULT '',
  capabilities       jsonb NOT NULL DEFAULT '{}', -- {publishable, renderable, translatable}
  storefront_access  boolean NOT NULL DEFAULT false,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  version            integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, type)
);
CREATE TRIGGER metaobject_definitions_set_updated_at BEFORE UPDATE ON metaobject_definitions FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE metaobject_status AS ENUM ('active', 'draft');

CREATE TABLE metaobjects (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  definition_id uuid NOT NULL,
  type          text NOT NULL,
  handle        text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  fields        jsonb NOT NULL DEFAULT '{}',
  status        metaobject_status NOT NULL DEFAULT 'active',
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  version       integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, type, handle),
  FOREIGN KEY (store_id, definition_id) REFERENCES metaobject_definitions (store_id, id)
);
CREATE INDEX metaobjects_list_idx ON metaobjects (store_id, type, updated_at DESC);
CREATE TRIGGER metaobjects_set_updated_at BEFORE UPDATE ON metaobjects FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- ---------- row level security ----------
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['products', 'product_tags', 'product_options', 'product_option_values', 'variants',
    'product_media', 'collections', 'collection_products', 'publications', 'metafield_definitions', 'metafields',
    'metaobject_definitions', 'metaobjects']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- The taxonomy is public catalogue data.
GRANT SELECT ON taxonomy_categories TO sooquna_app, sooquna_readonly;
REVOKE INSERT, UPDATE, DELETE ON taxonomy_categories FROM sooquna_app;

-- +goose Down
DROP TABLE metaobjects;
DROP TYPE metaobject_status;
DROP TABLE metaobject_definitions;
DROP TABLE metafields;
DROP TABLE metafield_definitions;
DROP TABLE publications;
DROP TABLE collection_products;
DROP TABLE collections;
DROP TYPE collection_sort;
DROP TYPE collection_kind;
DROP TABLE product_media;
DROP TYPE product_media_kind;
DROP TABLE variants;
DROP TYPE inventory_policy;
DROP TABLE product_option_values;
DROP TABLE product_options;
DROP TABLE product_tags;
DROP TABLE products;
DROP TYPE product_status;
DROP TABLE taxonomy_categories;
