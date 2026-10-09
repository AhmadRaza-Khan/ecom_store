-- Inventory & locations (specs 09). Quantities live per (item, location) in
-- state columns; every change is also a ledger row (inventory_adjustments) in
-- the same transaction, so levels can always be re-derived and verified.
-- Cost, HS code and origin stay on the variant (08): one source of truth.

-- +goose Up
CREATE TABLE locations (
  store_id              uuid NOT NULL REFERENCES stores (id),
  id                    uuid NOT NULL,
  name                  text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  address               jsonb NOT NULL DEFAULT '{}', -- {address1, address2, city, region, postal_code, country}
  phone                 text NOT NULL DEFAULT '',
  fulfils_online_orders boolean NOT NULL DEFAULT true,
  pickup_enabled        boolean NOT NULL DEFAULT false,
  pickup_instructions   text NOT NULL DEFAULT '',
  pickup_ready_time     text NOT NULL DEFAULT '1h',  -- 1h | 2h | 4h | 24h | 2d | 5d
  is_active             boolean NOT NULL DEFAULT true,
  position              integer NOT NULL DEFAULT 0,
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  version               integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, name)
);
CREATE TRIGGER locations_set_updated_at BEFORE UPDATE ON locations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE inventory_items (
  store_id            uuid NOT NULL,
  id                  uuid NOT NULL,
  variant_id          uuid NOT NULL,
  tracked             boolean NOT NULL DEFAULT true,
  low_stock_threshold integer CHECK (low_stock_threshold >= 0), -- NULL: store default
  created_at          timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, variant_id),
  FOREIGN KEY (store_id, variant_id) REFERENCES variants (store_id, id) ON DELETE CASCADE
);

CREATE TABLE inventory_levels (
  store_id          uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  location_id       uuid NOT NULL,
  available         integer NOT NULL DEFAULT 0,  -- may go negative only for "continue selling" variants
  committed         integer NOT NULL DEFAULT 0 CHECK (committed >= 0),
  reserved          integer NOT NULL DEFAULT 0 CHECK (reserved >= 0),
  incoming          integer NOT NULL DEFAULT 0 CHECK (incoming >= 0),
  damaged           integer NOT NULL DEFAULT 0 CHECK (damaged >= 0),
  safety_stock      integer NOT NULL DEFAULT 0 CHECK (safety_stock >= 0),
  quality_control   integer NOT NULL DEFAULT 0 CHECK (quality_control >= 0),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, inventory_item_id, location_id),
  FOREIGN KEY (store_id, inventory_item_id) REFERENCES inventory_items (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id)
);
CREATE INDEX inventory_levels_location_idx ON inventory_levels (store_id, location_id);
CREATE TRIGGER inventory_levels_set_updated_at BEFORE UPDATE ON inventory_levels FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE inventory_state AS ENUM ('available', 'committed', 'reserved', 'incoming', 'damaged', 'safety_stock', 'quality_control');
CREATE TYPE inventory_reason AS ENUM ('received', 'correction', 'sale', 'return_restock', 'damaged', 'shrinkage', 'transfer_out',
  'transfer_in', 'reservation', 'reservation_release', 'fulfillment', 'cycle_count', 'promotion', 'movement', 'other');

-- The ledger: append-only, partitioned monthly (no FKs: items may be deleted, history stays).
CREATE TABLE inventory_adjustments (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  location_id       uuid NOT NULL,
  state             inventory_state NOT NULL,
  delta             integer NOT NULL CHECK (delta <> 0),
  quantity_after    integer NOT NULL,
  reason            inventory_reason NOT NULL,
  reference_type    text NOT NULL DEFAULT '',  -- order, transfer, purchase_order, stock_count, checkout, import
  reference_id      text NOT NULL DEFAULT '',
  actor_type        text NOT NULL,
  actor_id          text NOT NULL DEFAULT '',
  actor_name        text NOT NULL DEFAULT '',
  note              text NOT NULL DEFAULT '',
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, created_at, id)
) PARTITION BY RANGE (created_at);
CREATE INDEX inventory_adjustments_item_idx ON inventory_adjustments (store_id, inventory_item_id, created_at DESC);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION ensure_monthly_partitions(p_table text, from_month date, months int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  m date;
  part text;
BEGIN
  IF p_table NOT IN ('audit_events', 'platform_audit_events', 'inventory_adjustments') THEN
    RAISE EXCEPTION 'table % is not managed', p_table;
  END IF;
  FOR i IN 0 .. months - 1 LOOP
    m := date_trunc('month', from_month)::date + make_interval(months => i);
    part := p_table || '_' || to_char(m, 'YYYYMM');
    IF to_regclass(part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
                     part, p_table, m, (m + interval '1 month')::date);
      EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
    END IF;
  END LOOP;
END;
$$;
-- +goose StatementEnd
SELECT ensure_monthly_partitions('inventory_adjustments', (now() - interval '1 month')::date, 4);

-- Checkout holds (available -> reserved), released on expiry (specs 09 §3).
CREATE TABLE inventory_reservations (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  checkout_id       uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  location_id       uuid NOT NULL,
  qty               integer NOT NULL CHECK (qty > 0),
  expires_at        timestamptz NOT NULL,
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, checkout_id, inventory_item_id, location_id)
);
CREATE INDEX inventory_reservations_expiry_idx ON inventory_reservations (expires_at);

-- Per-store document numbers (purchase orders #PO1001, transfers #T1001, counts #C1001).
CREATE TABLE store_counters (
  store_id uuid NOT NULL,
  kind     text NOT NULL,
  value    bigint NOT NULL,
  PRIMARY KEY (store_id, kind)
);

CREATE TABLE inventory_settings (
  store_id            uuid PRIMARY KEY REFERENCES stores (id),
  reserve_at          text NOT NULL DEFAULT 'checkout' CHECK (reserve_at IN ('checkout', 'order')),
  reservation_minutes integer NOT NULL DEFAULT 15 CHECK (reservation_minutes BETWEEN 1 AND 1440),
  low_stock_threshold integer NOT NULL DEFAULT 5 CHECK (low_stock_threshold >= 0),
  low_stock_digest    boolean NOT NULL DEFAULT true,
  updated_at          timestamptz NOT NULL DEFAULT now(),
  version             integer NOT NULL DEFAULT 1
);
CREATE TRIGGER inventory_settings_set_updated_at BEFORE UPDATE ON inventory_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- ---------- suppliers & purchase orders ----------
CREATE TABLE suppliers (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  contact    jsonb NOT NULL DEFAULT '{}',   -- {name, email, phone}
  address    jsonb NOT NULL DEFAULT '{}',
  currency   char(3) NOT NULL,
  notes      text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, name)
);
CREATE TRIGGER suppliers_set_updated_at BEFORE UPDATE ON suppliers FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE purchase_order_status AS ENUM ('draft', 'ordered', 'partially_received', 'received', 'closed', 'cancelled');

CREATE TABLE purchase_orders (
  store_id                uuid NOT NULL,
  id                      uuid NOT NULL,
  number                  bigint NOT NULL,
  supplier_id             uuid,
  destination_location_id uuid NOT NULL,
  status                  purchase_order_status NOT NULL DEFAULT 'draft',
  currency                char(3) NOT NULL,
  payment_terms           text NOT NULL DEFAULT '',
  expected_at             date,
  shipping_cost           bigint NOT NULL DEFAULT 0 CHECK (shipping_cost >= 0),
  reference               text NOT NULL DEFAULT '',   -- supplier's reference / invoice number
  notes                   text NOT NULL DEFAULT '',
  ordered_at              timestamptz,
  created_by              uuid,
  created_at              timestamptz NOT NULL DEFAULT now(),
  updated_at              timestamptz NOT NULL DEFAULT now(),
  version                 integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  FOREIGN KEY (store_id, supplier_id) REFERENCES suppliers (store_id, id),
  FOREIGN KEY (store_id, destination_location_id) REFERENCES locations (store_id, id)
);
CREATE INDEX purchase_orders_list_idx ON purchase_orders (store_id, created_at DESC);
CREATE TRIGGER purchase_orders_set_updated_at BEFORE UPDATE ON purchase_orders FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE purchase_order_lines (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  purchase_order_id uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  qty               integer NOT NULL CHECK (qty > 0),
  cost              bigint NOT NULL DEFAULT 0 CHECK (cost >= 0),   -- per unit, PO currency
  received_qty      integer NOT NULL DEFAULT 0 CHECK (received_qty >= 0),
  rejected_qty      integer NOT NULL DEFAULT 0 CHECK (rejected_qty >= 0),
  position          integer NOT NULL,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, purchase_order_id, inventory_item_id),
  FOREIGN KEY (store_id, purchase_order_id) REFERENCES purchase_orders (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, inventory_item_id) REFERENCES inventory_items (store_id, id),
  CHECK (received_qty + rejected_qty <= qty)
);

-- ---------- transfers ----------
CREATE TYPE inventory_transfer_status AS ENUM ('draft', 'in_transit', 'partially_received', 'received', 'cancelled');

CREATE TABLE inventory_transfers (
  store_id                uuid NOT NULL,
  id                      uuid NOT NULL,
  number                  bigint NOT NULL,
  origin_location_id      uuid NOT NULL,
  destination_location_id uuid NOT NULL,
  status                  inventory_transfer_status NOT NULL DEFAULT 'draft',
  expected_at             date,
  reference               text NOT NULL DEFAULT '',  -- tracking number / carrier
  notes                   text NOT NULL DEFAULT '',
  shipped_at              timestamptz,
  created_by              uuid,
  created_at              timestamptz NOT NULL DEFAULT now(),
  updated_at              timestamptz NOT NULL DEFAULT now(),
  version                 integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  FOREIGN KEY (store_id, origin_location_id) REFERENCES locations (store_id, id),
  FOREIGN KEY (store_id, destination_location_id) REFERENCES locations (store_id, id),
  CHECK (origin_location_id <> destination_location_id)
);
CREATE INDEX inventory_transfers_list_idx ON inventory_transfers (store_id, created_at DESC);
CREATE TRIGGER inventory_transfers_set_updated_at BEFORE UPDATE ON inventory_transfers FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE inventory_transfer_lines (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  transfer_id       uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  qty               integer NOT NULL CHECK (qty > 0),
  received_qty      integer NOT NULL DEFAULT 0 CHECK (received_qty >= 0),
  rejected_qty      integer NOT NULL DEFAULT 0 CHECK (rejected_qty >= 0),
  position          integer NOT NULL,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, transfer_id, inventory_item_id),
  FOREIGN KEY (store_id, transfer_id) REFERENCES inventory_transfers (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, inventory_item_id) REFERENCES inventory_items (store_id, id),
  CHECK (received_qty + rejected_qty <= qty)
);

-- ---------- stock counts ----------
CREATE TYPE stock_count_status AS ENUM ('open', 'applied', 'cancelled');

CREATE TABLE stock_counts (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  number      bigint NOT NULL,
  location_id uuid NOT NULL,
  name        text NOT NULL DEFAULT '',
  status      stock_count_status NOT NULL DEFAULT 'open',
  created_by  uuid,
  applied_at  timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id)
);
CREATE TRIGGER stock_counts_set_updated_at BEFORE UPDATE ON stock_counts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE stock_count_lines (
  store_id          uuid NOT NULL,
  stock_count_id    uuid NOT NULL,
  inventory_item_id uuid NOT NULL,
  expected          integer NOT NULL,        -- available when the count started
  counted           integer CHECK (counted >= 0),
  counted_at        timestamptz,
  PRIMARY KEY (store_id, stock_count_id, inventory_item_id),
  FOREIGN KEY (store_id, stock_count_id) REFERENCES stock_counts (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, inventory_item_id) REFERENCES inventory_items (store_id, id) ON DELETE CASCADE
);

-- ---------- row level security ----------
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['locations', 'inventory_items', 'inventory_levels', 'inventory_adjustments', 'inventory_reservations',
    'store_counters', 'inventory_settings', 'suppliers', 'purchase_orders', 'purchase_order_lines', 'inventory_transfers',
    'inventory_transfer_lines', 'stock_counts', 'stock_count_lines']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- The ledger is append-only for the app (corrections are new entries).
REVOKE UPDATE, DELETE ON inventory_adjustments FROM sooquna_app;

-- ---------- backfill existing stores and variants ----------
INSERT INTO locations (store_id, id, name, address)
SELECT s.id, gen_random_uuid(), 'Main location', jsonb_build_object('country', s.country)
FROM stores s WHERE NOT EXISTS (SELECT 1 FROM locations l WHERE l.store_id = s.id);

INSERT INTO inventory_settings (store_id) SELECT id FROM stores ON CONFLICT DO NOTHING;

INSERT INTO inventory_items (store_id, id, variant_id, tracked)
SELECT v.store_id, gen_random_uuid(), v.id, NOT p.gift_card
FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
WHERE v.inventory_item_id IS NULL;

UPDATE variants v SET inventory_item_id = i.id
FROM inventory_items i WHERE i.store_id = v.store_id AND i.variant_id = v.id AND v.inventory_item_id IS NULL;

INSERT INTO inventory_levels (store_id, inventory_item_id, location_id)
SELECT i.store_id, i.id, l.id FROM inventory_items i JOIN locations l ON l.store_id = i.store_id
ON CONFLICT DO NOTHING;

-- +goose Down
DROP TABLE stock_count_lines;
DROP TABLE stock_counts;
DROP TYPE stock_count_status;
DROP TABLE inventory_transfer_lines;
DROP TABLE inventory_transfers;
DROP TYPE inventory_transfer_status;
DROP TABLE purchase_order_lines;
DROP TABLE purchase_orders;
DROP TYPE purchase_order_status;
DROP TABLE suppliers;
DROP TABLE inventory_settings;
DROP TABLE store_counters;
DROP TABLE inventory_reservations;
DROP TABLE inventory_adjustments;
DROP TYPE inventory_reason;
DROP TYPE inventory_state;
DROP TABLE inventory_levels;
UPDATE variants SET inventory_item_id = NULL;
DROP TABLE inventory_items;
DROP TABLE locations;
