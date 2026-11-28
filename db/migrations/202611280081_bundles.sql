-- Bundles (specs-v2/51): a product whose variants are made of other
-- variants (a gift box = 1 oud + 2 bakhoor), or a mix-and-match box the
-- buyer fills from a collection at tiered prices. Bundles hold no stock of
-- their own: a bundle variant is available as many times as its scarcest
-- component allows, and selling one commits the components.

-- +goose Up
ALTER TABLE products ADD COLUMN kind text NOT NULL DEFAULT 'standard' CHECK (kind IN ('standard', 'bundle', 'mix_match'));

CREATE TABLE bundle_components (
  store_id             uuid NOT NULL REFERENCES stores (id),
  bundle_variant_id    uuid NOT NULL,
  component_variant_id uuid NOT NULL,
  quantity             integer NOT NULL CHECK (quantity BETWEEN 1 AND 100),
  option_mapping       jsonb NOT NULL DEFAULT '{}',
  position             integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, bundle_variant_id, component_variant_id),
  FOREIGN KEY (store_id, bundle_variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, component_variant_id) REFERENCES variants (store_id, id) ON DELETE RESTRICT,
  CHECK (bundle_variant_id <> component_variant_id)
);
CREATE INDEX bundle_components_component_idx ON bundle_components (store_id, component_variant_id);

CREATE TABLE mix_match_bundles (
  store_id         uuid NOT NULL REFERENCES stores (id),
  product_id       uuid NOT NULL,
  collection_id    uuid,                         -- pick from this collection…
  variant_ids      uuid[] NOT NULL DEFAULT '{}', -- …or from these variants
  sizes            jsonb NOT NULL DEFAULT '[]',  -- [{count, price}] in minor units, e.g. 3 for 100.00, 6 for 180.00
  allow_duplicates boolean NOT NULL DEFAULT true,
  updated_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, product_id),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);

-- How many of a bundle variant can be sold now: the scarcest component's
-- online stock divided by how many the bundle takes; NULL when no
-- component limits it (none tracked, or all sell past zero).
CREATE FUNCTION bundle_available(p_variant uuid) RETURNS integer STABLE LANGUAGE sql AS $$
  SELECT min(floor(coalesce((SELECT sum(l.available) FROM inventory_levels l JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
                             WHERE l.store_id = ci.store_id AND l.inventory_item_id = ci.id AND loc.is_active AND loc.fulfils_online_orders), 0)::numeric
                   / c.quantity))::integer
  FROM bundle_components c
  JOIN variants cv ON cv.store_id = c.store_id AND cv.id = c.component_variant_id
  JOIN inventory_items ci ON ci.store_id = cv.store_id AND ci.id = cv.inventory_item_id
  WHERE c.bundle_variant_id = p_variant AND ci.tracked AND cv.inventory_policy = 'deny'
$$;

-- A component's own sellable stock (NULL: not limited).
CREATE FUNCTION bundle_component_available(p_variant uuid) RETURNS integer STABLE LANGUAGE sql AS $$
  SELECT CASE WHEN ci.tracked AND cv.inventory_policy = 'deny' THEN
    coalesce((SELECT sum(l.available) FROM inventory_levels l JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
              WHERE l.store_id = ci.store_id AND l.inventory_item_id = ci.id AND loc.is_active AND loc.fulfils_online_orders), 0)::integer END
  FROM variants cv JOIN inventory_items ci ON ci.store_id = cv.store_id AND ci.id = cv.inventory_item_id
  WHERE cv.id = p_variant
$$;

ALTER TABLE bundle_components ENABLE ROW LEVEL SECURITY;
ALTER TABLE bundle_components FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON bundle_components
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE mix_match_bundles ENABLE ROW LEVEL SECURITY;
ALTER TABLE mix_match_bundles FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON mix_match_bundles
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP FUNCTION bundle_component_available(uuid);
DROP FUNCTION bundle_available(uuid);
DROP TABLE mix_match_bundles;
DROP TABLE bundle_components;
ALTER TABLE products DROP COLUMN kind;
