-- Orders, fulfillment, refunds and draft orders (specs 13), modelled on
-- Sooquna. An order is an immutable financial snapshot of what was bought;
-- statuses are independent dimensions (payment, fulfillment, state).
-- Order editing and returns build on these tables later.

-- +goose Up
CREATE TYPE order_financial_status AS ENUM ('pending', 'authorized', 'partially_paid', 'paid', 'partially_refunded', 'refunded', 'voided');
CREATE TYPE order_fulfillment_status AS ENUM ('unfulfilled', 'partially_fulfilled', 'fulfilled', 'scheduled', 'on_hold');
CREATE TYPE order_state AS ENUM ('open', 'archived', 'cancelled');

CREATE TABLE orders (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  number             bigint NOT NULL,
  name               text NOT NULL,                 -- "#1001"
  token              text NOT NULL,                 -- order status page (the checkout token)
  checkout_id        uuid,
  draft_order_id     uuid,
  customer_id        uuid,
  email              text,
  phone              text,
  currency           text NOT NULL,
  locale             text NOT NULL DEFAULT 'en',
  source             text NOT NULL DEFAULT 'web' CHECK (source IN ('web', 'draft', 'api', 'pos')),
  financial_status   order_financial_status NOT NULL DEFAULT 'pending',
  fulfillment_status order_fulfillment_status NOT NULL DEFAULT 'unfulfilled',
  state              order_state NOT NULL DEFAULT 'open',
  delivery_method    text NOT NULL DEFAULT 'shipping' CHECK (delivery_method IN ('shipping', 'local_delivery', 'pickup', 'none')),
  payment_method     text NOT NULL DEFAULT '',      -- cod | skipcash | manual
  -- Money (minor units). total = subtotal - order_discount + shipping
  --   + tax (when prices exclude it) + tip + payment_fee — enforced below.
  subtotal           bigint NOT NULL,               -- lines after product discounts
  order_discount     bigint NOT NULL DEFAULT 0,
  total_discounts    bigint NOT NULL DEFAULT 0,     -- product + order + shipping discounts
  total_shipping     bigint NOT NULL DEFAULT 0,
  total_tax          bigint NOT NULL DEFAULT 0,
  taxes_included     boolean NOT NULL DEFAULT false,
  tip                bigint NOT NULL DEFAULT 0,
  payment_fee        bigint NOT NULL DEFAULT 0,
  total              bigint NOT NULL,
  total_received     bigint NOT NULL DEFAULT 0,     -- captured / marked paid
  total_refunded     bigint NOT NULL DEFAULT 0,
  shipping_address   jsonb,
  billing_address    jsonb,
  shipping_line      jsonb,                         -- {title, price, discount, kind, handle, location_id, slot}
  discount_applications jsonb NOT NULL DEFAULT '[]',
  discount_codes     text[] NOT NULL DEFAULT '{}',
  tax_lines          jsonb NOT NULL DEFAULT '[]',   -- summary per tax
  note               text NOT NULL DEFAULT '',
  attributes         jsonb NOT NULL DEFAULT '{}',
  marketing_email    boolean NOT NULL DEFAULT false,
  client_details     jsonb NOT NULL DEFAULT '{}',
  cancelled_at       timestamptz,
  cancel_reason      text,
  closed_at          timestamptz,
  processed_at       timestamptz NOT NULL DEFAULT now(),
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  version            integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number),
  UNIQUE (store_id, checkout_id),
  CHECK (total = subtotal - order_discount + total_shipping + CASE WHEN taxes_included THEN 0 ELSE total_tax END + tip + payment_fee),
  CHECK (total_refunded <= total_received)
);
CREATE INDEX orders_processed_idx ON orders (store_id, processed_at DESC, id);
CREATE INDEX orders_status_idx ON orders (store_id, fulfillment_status, state);
CREATE INDEX orders_financial_idx ON orders (store_id, financial_status, state);
CREATE INDEX orders_customer_idx ON orders (store_id, customer_id, processed_at DESC);
CREATE INDEX orders_token_idx ON orders (store_id, token);
CREATE TRIGGER orders_set_updated_at BEFORE UPDATE ON orders FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE order_lines (
  store_id             uuid NOT NULL,
  id                   uuid NOT NULL,
  order_id             uuid NOT NULL,
  position             integer NOT NULL,
  variant_id           uuid,                  -- NULL for custom items (draft orders)
  product_id           uuid,
  inventory_item_id    uuid,
  location_id          uuid,                  -- where it ships from (09 allocation)
  title                text NOT NULL,
  variant_title        text NOT NULL DEFAULT '',
  sku                  text NOT NULL DEFAULT '',
  vendor               text NOT NULL DEFAULT '',
  image                text NOT NULL DEFAULT '',
  quantity             integer NOT NULL CHECK (quantity > 0),
  price                bigint NOT NULL,       -- unit price as sold
  original_price       bigint NOT NULL,       -- compare-at shown, if any (else = price)
  total_discount       bigint NOT NULL DEFAULT 0, -- product + order allocations
  discount_allocations jsonb NOT NULL DEFAULT '[]',
  tax                  bigint NOT NULL DEFAULT 0,
  tax_lines            jsonb NOT NULL DEFAULT '[]',
  properties           jsonb NOT NULL DEFAULT '{}',
  requires_shipping    boolean NOT NULL DEFAULT true,
  taxable              boolean NOT NULL DEFAULT true,
  gift_card            boolean NOT NULL DEFAULT false,
  weight_grams         integer NOT NULL DEFAULT 0,
  fulfilled_quantity   integer NOT NULL DEFAULT 0,
  refunded_quantity    integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE,
  CHECK (fulfilled_quantity >= 0 AND refunded_quantity >= 0 AND fulfilled_quantity <= quantity AND refunded_quantity <= quantity)
);
CREATE INDEX order_lines_order_idx ON order_lines (store_id, order_id, position);

CREATE TABLE order_tags (
  store_id uuid NOT NULL,
  order_id uuid NOT NULL,
  tag      text NOT NULL CHECK (length(tag) BETWEEN 1 AND 255),
  PRIMARY KEY (store_id, order_id, tag),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX order_tags_tag_idx ON order_tags (store_id, lower(tag));

-- Timeline: system events and staff comments.
CREATE TABLE order_events (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  order_id    uuid NOT NULL,
  kind        text NOT NULL,                 -- placed | paid | fulfilled | comment | ...
  message     text NOT NULL DEFAULT '',
  data        jsonb NOT NULL DEFAULT '{}',
  author_type text NOT NULL DEFAULT 'system', -- system | user | customer
  author_id   text NOT NULL DEFAULT '',
  author_name text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX order_events_order_idx ON order_events (store_id, order_id, created_at);

-- What each location has to send (Sooquna fulfillment orders).
CREATE TYPE fulfillment_order_status AS ENUM ('open', 'in_progress', 'on_hold', 'closed', 'cancelled');
CREATE TABLE fulfillment_orders (
  store_id        uuid NOT NULL,
  id              uuid NOT NULL,
  order_id        uuid NOT NULL,
  location_id     uuid,
  delivery_method text NOT NULL DEFAULT 'shipping' CHECK (delivery_method IN ('shipping', 'local_delivery', 'pickup', 'none')),
  status          fulfillment_order_status NOT NULL DEFAULT 'open',
  hold_reason     text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX fulfillment_orders_order_idx ON fulfillment_orders (store_id, order_id);
CREATE TRIGGER fulfillment_orders_set_updated_at BEFORE UPDATE ON fulfillment_orders FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE fulfillment_order_lines (
  store_id             uuid NOT NULL,
  fulfillment_order_id uuid NOT NULL,
  order_line_id        uuid NOT NULL,
  quantity             integer NOT NULL CHECK (quantity >= 0),
  remaining            integer NOT NULL CHECK (remaining >= 0),
  PRIMARY KEY (store_id, fulfillment_order_id, order_line_id),
  FOREIGN KEY (store_id, fulfillment_order_id) REFERENCES fulfillment_orders (store_id, id) ON DELETE CASCADE,
  CHECK (remaining <= quantity)
);

-- Shipments / handovers.
CREATE TABLE fulfillments (
  store_id             uuid NOT NULL,
  id                   uuid NOT NULL,
  order_id             uuid NOT NULL,
  fulfillment_order_id uuid NOT NULL,
  name                 text NOT NULL,          -- "#1001-F1"
  location_id          uuid,
  status               text NOT NULL DEFAULT 'success' CHECK (status IN ('success', 'cancelled')),
  -- in_transit | out_for_delivery | delivered | ready_for_pickup | picked_up | failure
  shipment_status      text NOT NULL DEFAULT '',
  tracking_company     text NOT NULL DEFAULT '',
  tracking_number      text NOT NULL DEFAULT '',
  tracking_url         text NOT NULL DEFAULT '',
  notify_customer      boolean NOT NULL DEFAULT true,
  created_by           text NOT NULL DEFAULT '',
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE
);
CREATE INDEX fulfillments_order_idx ON fulfillments (store_id, order_id, created_at);
CREATE TRIGGER fulfillments_set_updated_at BEFORE UPDATE ON fulfillments FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE fulfillment_lines (
  store_id       uuid NOT NULL,
  fulfillment_id uuid NOT NULL,
  order_line_id  uuid NOT NULL,
  quantity       integer NOT NULL CHECK (quantity > 0),
  PRIMARY KEY (store_id, fulfillment_id, order_line_id),
  FOREIGN KEY (store_id, fulfillment_id) REFERENCES fulfillments (store_id, id) ON DELETE CASCADE
);

CREATE TABLE refunds (
  store_id        uuid NOT NULL,
  id              uuid NOT NULL,
  order_id        uuid NOT NULL,
  note            text NOT NULL DEFAULT '',
  amount          bigint NOT NULL CHECK (amount >= 0),
  shipping_amount bigint NOT NULL DEFAULT 0 CHECK (shipping_amount >= 0),
  restock         boolean NOT NULL DEFAULT false,
  created_by      text NOT NULL DEFAULT '',
  idempotency_key text,
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, order_id) REFERENCES orders (store_id, id) ON DELETE CASCADE,
  UNIQUE (store_id, idempotency_key)
);
CREATE INDEX refunds_order_idx ON refunds (store_id, order_id);
CREATE TABLE refund_lines (
  store_id      uuid NOT NULL,
  refund_id     uuid NOT NULL,
  order_line_id uuid NOT NULL,
  quantity      integer NOT NULL CHECK (quantity > 0),
  restock_type  text NOT NULL DEFAULT 'no_restock' CHECK (restock_type IN ('no_restock', 'cancel', 'return')),
  location_id   uuid,
  subtotal      bigint NOT NULL,
  tax           bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, refund_id, order_line_id),
  FOREIGN KEY (store_id, refund_id) REFERENCES refunds (store_id, id) ON DELETE CASCADE
);

-- Phone/WhatsApp sales: built in the admin, completed into an order.
CREATE TABLE draft_orders (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  number           integer NOT NULL,          -- D1, D2, …
  status           text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'invoice_sent', 'completed')),
  customer_id      uuid,
  email            text,
  phone            text,
  currency         text NOT NULL,
  lines            jsonb NOT NULL DEFAULT '[]', -- [{variant_id | custom: {title, price, taxable, requires_shipping}, quantity}]
  discount         jsonb,                       -- {type: percentage|fixed_amount, value, reason}
  shipping         jsonb,                       -- {title, price}
  shipping_address jsonb,
  billing_address  jsonb,
  tax_exempt       boolean NOT NULL DEFAULT false,
  note             text NOT NULL DEFAULT '',
  tags             text[] NOT NULL DEFAULT '{}',
  order_id         uuid,
  completed_at     timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  version          integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, number)
);
CREATE INDEX draft_orders_list_idx ON draft_orders (store_id, updated_at DESC, id);
CREATE TRIGGER draft_orders_set_updated_at BEFORE UPDATE ON draft_orders FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['orders', 'order_lines', 'order_tags', 'order_events', 'fulfillment_orders', 'fulfillment_order_lines',
    'fulfillments', 'fulfillment_lines', 'refunds', 'refund_lines', 'draft_orders']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd
-- Orders are never deleted (they're the store's financial record): archive or cancel.
REVOKE DELETE ON orders, order_lines, refunds, refund_lines FROM sooquna_app;

-- +goose Down
DROP TABLE draft_orders;
DROP TABLE refund_lines;
DROP TABLE refunds;
DROP TABLE fulfillment_lines;
DROP TABLE fulfillments;
DROP TABLE fulfillment_order_lines;
DROP TABLE fulfillment_orders;
DROP TYPE fulfillment_order_status;
DROP TABLE order_events;
DROP TABLE order_tags;
DROP TABLE order_lines;
DROP TABLE orders;
DROP TYPE order_state;
DROP TYPE order_fulfillment_status;
DROP TYPE order_financial_status;
