-- Order-side store features (specs 39): cash on delivery confirmation,
-- gift messages, return requests, bestseller ranks.

-- +goose Up
-- COD confirmation: pending until the customer (or staff) confirms.
ALTER TABLE orders ADD COLUMN cod_status text CHECK (cod_status IN ('pending', 'confirmed', 'declined'));
ALTER TABLE orders ADD COLUMN cod_confirmed_at timestamptz;
ALTER TABLE orders ADD COLUMN cod_confirmed_by text NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN cod_reminded_at timestamptz;
CREATE INDEX orders_cod_pending_idx ON orders (store_id, created_at) WHERE cod_status = 'pending';

-- Gift messages: written at checkout, printed for the packer.
ALTER TABLE checkouts ADD COLUMN gift boolean NOT NULL DEFAULT false;
ALTER TABLE checkouts ADD COLUMN gift_message text NOT NULL DEFAULT '' CHECK (length(gift_message) <= 1000);
ALTER TABLE orders ADD COLUMN gift boolean NOT NULL DEFAULT false;
ALTER TABLE orders ADD COLUMN gift_message text NOT NULL DEFAULT '' CHECK (length(gift_message) <= 1000);

-- Return requests from the customer's account.
CREATE TABLE return_requests (
  store_id       uuid NOT NULL REFERENCES stores (id),
  id             uuid NOT NULL,
  order_id       uuid NOT NULL,
  customer_id    uuid,
  name           text NOT NULL,           -- "#1001-R1"
  status         text NOT NULL DEFAULT 'requested'
                 CHECK (status IN ('requested', 'approved', 'declined', 'received', 'closed', 'cancelled')),
  kind           text NOT NULL DEFAULT 'refund' CHECK (kind IN ('refund', 'exchange')),
  lines          jsonb NOT NULL,          -- [{line_id, quantity, reason, note, exchange_for}]
  customer_note  text NOT NULL DEFAULT '' CHECK (length(customer_note) <= 1000),
  decline_reason text NOT NULL DEFAULT '' CHECK (length(decline_reason) <= 1000),
  instructions   text NOT NULL DEFAULT '' CHECK (length(instructions) <= 2000),
  staff_note     text NOT NULL DEFAULT '',
  refund_id      uuid,
  approved_at    timestamptz,
  received_at    timestamptz,
  closed_at      timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, name),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX return_requests_order_idx ON return_requests (store_id, order_id);
CREATE INDEX return_requests_status_idx ON return_requests (store_id, status, created_at DESC);
CREATE TRIGGER return_requests_set_updated_at BEFORE UPDATE ON return_requests FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Units sold recently, ranked per store (bestseller badges), refreshed daily.
CREATE TABLE product_sales_ranks (
  store_id   uuid NOT NULL REFERENCES stores (id),
  product_id uuid NOT NULL,
  units      integer NOT NULL,
  rank       integer NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, product_id)
);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['return_requests', 'product_sales_ranks']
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
DROP TABLE product_sales_ranks;
DROP TABLE return_requests;
ALTER TABLE orders DROP COLUMN gift_message;
ALTER TABLE orders DROP COLUMN gift;
ALTER TABLE checkouts DROP COLUMN gift_message;
ALTER TABLE checkouts DROP COLUMN gift;
DROP INDEX orders_cod_pending_idx;
ALTER TABLE orders DROP COLUMN cod_reminded_at;
ALTER TABLE orders DROP COLUMN cod_confirmed_by;
ALTER TABLE orders DROP COLUMN cod_confirmed_at;
ALTER TABLE orders DROP COLUMN cod_status;
