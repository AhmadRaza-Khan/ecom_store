-- Courier integrations (specs 14 §4): a store connects its own courier
-- accounts (Aramex, DHL Express, NBOX); labels bought from the order page
-- become shipments that are tracked until delivered.

-- +goose Up
CREATE TABLE carrier_accounts (
  store_id         uuid NOT NULL REFERENCES stores (id),
  carrier          text NOT NULL CHECK (carrier IN ('aramex', 'dhl_express', 'nbox')),
  enabled          boolean NOT NULL DEFAULT false,
  test_mode        boolean NOT NULL DEFAULT true,
  credentials_enc  bytea,                         -- JSON, encrypted
  credentials_hint jsonb NOT NULL DEFAULT '{}',   -- masked values for the admin
  settings         jsonb NOT NULL DEFAULT '{}',   -- webhook key, registered webhook id
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  version          integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, carrier)
);
CREATE TRIGGER carrier_accounts_set_updated_at BEFORE UPDATE ON carrier_accounts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE shipments (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  order_id        uuid NOT NULL,
  fulfillment_id  uuid NOT NULL,
  carrier         text NOT NULL,
  service         text NOT NULL DEFAULT '',
  external_ref    text NOT NULL,               -- the courier's id for the shipment
  tracking_number text NOT NULL,
  tracking_url    text NOT NULL DEFAULT '',
  -- label_pending | active | delivered | failed | returned | cancelled
  status          text NOT NULL DEFAULT 'active',
  shipment_status text NOT NULL DEFAULT '',     -- the fulfillment's status from tracking
  label           bytea,                        -- PDF
  test            boolean NOT NULL DEFAULT false,
  cod_amount      bigint NOT NULL DEFAULT 0,
  currency        text NOT NULL,
  weight_grams    bigint NOT NULL DEFAULT 0,
  events          jsonb NOT NULL DEFAULT '[]',  -- tracking events, newest last
  polled_at       timestamptz,
  finished_at     timestamptz,                  -- delivered, failed, returned or cancelled
  created_by      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, fulfillment_id) REFERENCES fulfillments (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX shipments_ref_idx ON shipments (store_id, carrier, external_ref);
CREATE INDEX shipments_order_idx ON shipments (store_id, order_id, created_at);
CREATE INDEX shipments_tracking_idx ON shipments (polled_at NULLS FIRST) WHERE status IN ('active', 'label_pending');
CREATE TRIGGER shipments_set_updated_at BEFORE UPDATE ON shipments FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['carrier_accounts', 'shipments']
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
DROP TABLE shipments;
DROP TABLE carrier_accounts;
