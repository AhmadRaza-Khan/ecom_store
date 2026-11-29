-- Point of sale (specs-v2/39): registered devices at a location, staff PIN
-- sessions on a device, shifts and cash, offline sales synced once, receipt
-- templates per location, and POS details on orders.

-- +goose Up

-- A pairing code shown in the admin; the device enters it once to register.
CREATE TABLE pos_pairing_codes (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  location_id uuid NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  code_hash   bytea NOT NULL UNIQUE,
  expires_at  timestamptz NOT NULL,
  used_at     timestamptz,
  device_id   uuid,
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id) ON DELETE CASCADE
);

CREATE TABLE pos_devices (
  store_id          uuid NOT NULL REFERENCES stores (id),
  id                uuid NOT NULL,
  location_id       uuid NOT NULL,
  name              text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  device_token_hash bytea NOT NULL UNIQUE,
  platform          text NOT NULL DEFAULT '' CHECK (length(platform) <= 30),
  app_version       text NOT NULL DEFAULT '' CHECK (length(app_version) <= 30),
  -- Receipt printer (ESC/POS over Bluetooth or LAN), tips, cash drawer…
  settings          jsonb NOT NULL DEFAULT '{}',
  last_seen_at      timestamptz,
  revoked_at        timestamptz,
  created_by        uuid,
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id)
);
CREATE INDEX pos_devices_location_idx ON pos_devices (store_id, location_id) WHERE revoked_at IS NULL;

-- A staff member's POS PIN (4–6 digits), per store. The PIN unlocks a
-- registered device; it's never a password anywhere else.
CREATE TABLE pos_staff_pins (
  store_id        uuid NOT NULL REFERENCES stores (id),
  user_id         uuid NOT NULL,
  pin_hash        text NOT NULL,
  failed_attempts integer NOT NULL DEFAULT 0,
  locked_until    timestamptz,
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, user_id)
);

-- A staff member signed in on a device (short-lived, bound to the device).
CREATE TABLE pos_sessions (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  device_id  uuid NOT NULL,
  user_id    uuid NOT NULL,
  token_hash bytea NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  ended_at   timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, device_id) REFERENCES pos_devices (store_id, id) ON DELETE CASCADE
);

CREATE TABLE pos_shifts (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  number        bigint NOT NULL,
  device_id     uuid NOT NULL,
  location_id   uuid NOT NULL,
  currency      char(3) NOT NULL,
  opened_by     uuid NOT NULL,
  opened_by_name text NOT NULL DEFAULT '',
  opened_at     timestamptz NOT NULL DEFAULT now(),
  opening_float bigint NOT NULL DEFAULT 0 CHECK (opening_float >= 0),
  closed_by     uuid,
  closed_by_name text NOT NULL DEFAULT '',
  closed_at     timestamptz,
  expected_cash bigint,
  counted_cash  bigint,
  variance      bigint,
  notes         text NOT NULL DEFAULT '',
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  FOREIGN KEY (store_id, device_id) REFERENCES pos_devices (store_id, id)
);
-- One open shift per device.
CREATE UNIQUE INDEX pos_shifts_open_idx ON pos_shifts (store_id, device_id) WHERE closed_at IS NULL;

CREATE TABLE pos_cash_movements (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  shift_id   uuid NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('float', 'in', 'out', 'sale', 'refund')),
  amount     bigint NOT NULL CHECK (amount >= 0), -- minor units; kind says the direction
  reason     text NOT NULL DEFAULT '',
  order_id   uuid,
  actor_id   uuid,
  actor_name text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, shift_id) REFERENCES pos_shifts (store_id, id)
);
CREATE INDEX pos_cash_movements_shift_idx ON pos_cash_movements (store_id, shift_id, created_at);

-- Sales made offline, received in batches; processed once per key.
CREATE TABLE pos_offline_sales (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  device_id       uuid NOT NULL,
  idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 8 AND 100),
  payload         jsonb NOT NULL,
  received_at     timestamptz NOT NULL DEFAULT now(),
  processed_at    timestamptz,
  order_id        uuid,
  error           text,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, idempotency_key)
);

CREATE TABLE pos_receipt_templates (
  store_id      uuid NOT NULL REFERENCES stores (id),
  location_id   uuid NOT NULL,
  header_text   text NOT NULL DEFAULT '' CHECK (length(header_text) <= 500),
  footer_text   text NOT NULL DEFAULT '' CHECK (length(footer_text) <= 500),
  logo_asset_id uuid,
  show_qr       boolean NOT NULL DEFAULT true,  -- the digital receipt / tax invoice
  layout        jsonb NOT NULL DEFAULT '{}',
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, location_id),
  FOREIGN KEY (store_id, location_id) REFERENCES locations (store_id, id) ON DELETE CASCADE
);

ALTER TABLE orders ADD COLUMN pos_device_id uuid;
ALTER TABLE orders ADD COLUMN pos_shift_id uuid;
ALTER TABLE orders ADD COLUMN pos_location_id uuid;
ALTER TABLE orders ADD COLUMN staff_member_id uuid;
CREATE INDEX orders_pos_shift_idx ON orders (store_id, pos_shift_id) WHERE pos_shift_id IS NOT NULL;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['pos_pairing_codes', 'pos_devices', 'pos_staff_pins', 'pos_sessions', 'pos_shifts', 'pos_cash_movements',
    'pos_offline_sales', 'pos_receipt_templates']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Lookups before the store is known: a device's pairing code, then its
-- device token on every request.
-- +goose StatementBegin
CREATE FUNCTION pos_pairing_by_code(p_hash bytea) RETURNS TABLE (store_id uuid, id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, id FROM pos_pairing_codes WHERE code_hash = p_hash AND used_at IS NULL AND expires_at > now()
$$;
CREATE FUNCTION pos_device_by_token(p_hash bytea) RETURNS TABLE (store_id uuid, id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, id FROM pos_devices WHERE device_token_hash = p_hash AND revoked_at IS NULL
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION pos_pairing_by_code(bytea), pos_device_by_token(bytea) TO sooquna_app, sooquna_platform;

-- POS locations per plan (the POS add-on per location, 29).
UPDATE plans SET limits = limits || jsonb_build_object('pos_locations', CASE coalesce(family, key)
  WHEN 'starter' THEN 1 WHEN 'basic' THEN 1 WHEN 'grow' THEN 3 WHEN 'advanced' THEN 10 ELSE 1 END);

-- +goose Down
UPDATE plans SET limits = limits - 'pos_locations';
DROP FUNCTION pos_device_by_token(bytea);
DROP FUNCTION pos_pairing_by_code(bytea);
DROP INDEX orders_pos_shift_idx;
ALTER TABLE orders DROP COLUMN staff_member_id;
ALTER TABLE orders DROP COLUMN pos_location_id;
ALTER TABLE orders DROP COLUMN pos_shift_id;
ALTER TABLE orders DROP COLUMN pos_device_id;
DROP TABLE pos_receipt_templates;
DROP TABLE pos_offline_sales;
DROP TABLE pos_cash_movements;
DROP TABLE pos_shifts;
DROP TABLE pos_sessions;
DROP TABLE pos_staff_pins;
DROP TABLE pos_devices;
DROP TABLE pos_pairing_codes;
