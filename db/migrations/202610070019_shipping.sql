-- Shipping & delivery (specs 14 §1-3, §7), phase 2 part: Shopify's shipping
-- profiles (products that share rates) -> location groups (where they ship
-- from) -> zones (where they ship to) -> rates; local delivery areas per
-- location with delivery slots; packages. Courier accounts, shipments and
-- labels come with module 14's courier integrations (phase 4).
--
-- Geometry (radius / polygon) is matched in Go (internal/shipping): a location
-- has a handful of areas, and PostGIS isn't a trusted extension (it needs a
-- superuser to install, also on managed Postgres).

-- +goose Up
CREATE TABLE shipping_profiles (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  is_default boolean NOT NULL DEFAULT false, -- "General profile": every variant not in a custom profile
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX shipping_profiles_default_idx ON shipping_profiles (store_id) WHERE is_default;
CREATE TRIGGER shipping_profiles_set_updated_at BEFORE UPDATE ON shipping_profiles FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Custom profile membership; a variant is in at most one custom profile.
CREATE TABLE shipping_profile_variants (
  store_id   uuid NOT NULL,
  profile_id uuid NOT NULL,
  variant_id uuid NOT NULL,
  PRIMARY KEY (store_id, variant_id),
  FOREIGN KEY (store_id, profile_id) REFERENCES shipping_profiles (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE
);
CREATE INDEX shipping_profile_variants_profile_idx ON shipping_profile_variants (store_id, profile_id);

CREATE TABLE shipping_location_groups (
  store_id     uuid NOT NULL,
  id           uuid NOT NULL,
  profile_id   uuid NOT NULL,
  location_ids uuid[] NOT NULL DEFAULT '{}',
  position     integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, profile_id) REFERENCES shipping_profiles (store_id, id) ON DELETE CASCADE
);

CREATE TABLE shipping_zones (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  location_group_id uuid NOT NULL,
  name              text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  countries         jsonb NOT NULL DEFAULT '[]', -- [{code, provinces: [] = whole country}]; code "*" = rest of world
  position          integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, location_group_id) REFERENCES shipping_location_groups (store_id, id) ON DELETE CASCADE
);

CREATE TYPE shipping_rate_type AS ENUM ('flat', 'price_based', 'weight_based');
CREATE TABLE shipping_rates (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  zone_id     uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  type        shipping_rate_type NOT NULL DEFAULT 'flat',
  price       bigint NOT NULL DEFAULT 0 CHECK (price >= 0),  -- minor units
  min_value   bigint CHECK (min_value >= 0),                -- price_based: minor units; weight_based: grams
  max_value   bigint CHECK (max_value >= 0),
  free_over   bigint CHECK (free_over > 0),                 -- free when the order subtotal reaches this
  transit     text NOT NULL DEFAULT '',                     -- economy | standard | express | ''
  description text NOT NULL DEFAULT '',                     -- delivery promise shown at checkout
  position    integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, zone_id) REFERENCES shipping_zones (store_id, id) ON DELETE CASCADE,
  CHECK (min_value IS NULL OR max_value IS NULL OR min_value <= max_value)
);

-- Local delivery, per location (specs 14 §2).
CREATE TABLE local_delivery_settings (
  store_id     uuid NOT NULL,
  location_id  uuid NOT NULL,
  enabled      boolean NOT NULL DEFAULT false,
  instructions text NOT NULL DEFAULT '',         -- shown at checkout
  -- {slots: [{days: [0-6], start: "HH:MM", end: "HH:MM", capacity}], same_day_cutoff: "HH:MM" | "",
  --  lead_days, days_ahead, blackout_dates: ["YYYY-MM-DD"]}
  schedule     jsonb NOT NULL DEFAULT '{}',
  updated_at   timestamptz NOT NULL DEFAULT now(),
  version      integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, location_id),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER local_delivery_settings_set_updated_at BEFORE UPDATE ON local_delivery_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE local_delivery_areas (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  location_id uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  kind        text NOT NULL CHECK (kind IN ('radius', 'polygon', 'codes')),
  radius_m    integer CHECK (radius_m > 0),
  polygon     jsonb,                              -- [[lng, lat], ...] (open ring)
  codes       text[] NOT NULL DEFAULT '{}',       -- Qatar zone numbers, postal codes ("123*" = prefix)
  price       bigint NOT NULL DEFAULT 0 CHECK (price >= 0),
  min_order   bigint NOT NULL DEFAULT 0 CHECK (min_order >= 0),
  free_over   bigint CHECK (free_over > 0),
  position    integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id) ON DELETE CASCADE,
  CHECK (kind <> 'radius' OR radius_m IS NOT NULL),
  CHECK (kind <> 'polygon' OR jsonb_array_length(polygon) >= 3)
);
CREATE INDEX local_delivery_areas_location_idx ON local_delivery_areas (store_id, location_id, position);

-- Slot capacity: booked never exceeds capacity (the row lock serializes
-- concurrent checkouts); holds expire unless the order confirms them.
CREATE TABLE delivery_slot_capacity (
  store_id    uuid NOT NULL,
  location_id uuid NOT NULL,
  day         date NOT NULL,
  slot_key    text NOT NULL,                     -- "10:00-13:00"
  capacity    integer NOT NULL CHECK (capacity >= 0),
  booked      integer NOT NULL DEFAULT 0 CHECK (booked >= 0),
  PRIMARY KEY (store_id, location_id, day, slot_key),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id) ON DELETE CASCADE,
  CHECK (booked <= capacity)
);
CREATE TABLE delivery_slot_holds (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  location_id uuid NOT NULL,
  day         date NOT NULL,
  slot_key    text NOT NULL,
  ref         text NOT NULL,                     -- checkout token / order id
  expires_at  timestamptz,                       -- NULL once confirmed by an order
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, ref),
  FOREIGN KEY (store_id, location_id, day, slot_key) REFERENCES delivery_slot_capacity (store_id, location_id, day, slot_key) ON DELETE CASCADE
);
CREATE INDEX delivery_slot_holds_expiry_idx ON delivery_slot_holds (expires_at) WHERE expires_at IS NOT NULL;

CREATE TABLE shipping_packages (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  type         text NOT NULL DEFAULT 'box' CHECK (type IN ('box', 'envelope', 'soft_package')),
  length       numeric(8, 2) NOT NULL CHECK (length > 0),
  width        numeric(8, 2) NOT NULL CHECK (width > 0),
  height       numeric(8, 2) NOT NULL CHECK (height >= 0),
  unit         text NOT NULL DEFAULT 'cm' CHECK (unit IN ('cm', 'in')),
  weight_grams integer NOT NULL DEFAULT 0 CHECK (weight_grams >= 0), -- empty package
  is_default   boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX shipping_packages_default_idx ON shipping_packages (store_id) WHERE is_default;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['shipping_profiles', 'shipping_profile_variants', 'shipping_location_groups', 'shipping_zones', 'shipping_rates',
    'local_delivery_settings', 'local_delivery_areas', 'delivery_slot_capacity', 'delivery_slot_holds', 'shipping_packages']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Existing stores: a General profile shipping from all their locations to a
-- Domestic zone (no rates yet: the setup guide asks the merchant for them).
-- +goose StatementBegin
DO $$
DECLARE s record; p uuid; g uuid;
BEGIN
  FOR s IN SELECT id, country FROM stores LOOP
    IF NOT EXISTS (SELECT 1 FROM shipping_profiles WHERE store_id = s.id AND is_default) THEN
      p := gen_random_uuid(); g := gen_random_uuid();
      INSERT INTO shipping_profiles (store_id, id, name, is_default) VALUES (s.id, p, 'General profile', true);
      INSERT INTO shipping_location_groups (store_id, id, profile_id, location_ids)
        VALUES (s.id, g, p, coalesce((SELECT array_agg(id ORDER BY position) FROM locations WHERE store_id = s.id AND is_active), '{}'));
      INSERT INTO shipping_zones (store_id, id, location_group_id, name, countries)
        VALUES (s.id, gen_random_uuid(), g, 'Domestic', jsonb_build_array(jsonb_build_object('code', s.country, 'provinces', '[]'::jsonb)));
    END IF;
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE shipping_packages;
DROP TABLE delivery_slot_holds;
DROP TABLE delivery_slot_capacity;
DROP TABLE local_delivery_areas;
DROP TABLE local_delivery_settings;
DROP TABLE shipping_rates;
DROP TYPE shipping_rate_type;
DROP TABLE shipping_zones;
DROP TABLE shipping_location_groups;
DROP TABLE shipping_profile_variants;
DROP TABLE shipping_profiles;
