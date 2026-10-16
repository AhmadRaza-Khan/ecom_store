-- Gift cards (specs 16 §4): sold as products, issued by staff or as a
-- refund; redeemed at checkout as a payment (not a discount), partly and
-- several per checkout. Codes are stored hashed with the last 4 for display.

-- +goose Up
CREATE TABLE gift_cards (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  code_hash       bytea NOT NULL,                  -- SHA-256 of the normalized code
  last4           text NOT NULL CHECK (length(last4) = 4),
  code_enc        bytea,                           -- the code, encrypted, only until it's delivered (scheduled sends)
  initial_value   bigint NOT NULL CHECK (initial_value > 0),
  balance         bigint NOT NULL CHECK (balance >= 0),
  currency        text NOT NULL,
  disabled_at     timestamptz,
  expires_on      date,
  customer_id     uuid,
  recipient_email citext,
  recipient_name  text NOT NULL DEFAULT '' CHECK (length(recipient_name) <= 255),
  message         text NOT NULL DEFAULT '' CHECK (length(message) <= 1000),
  send_at         timestamptz,                     -- scheduled delivery to the recipient
  sent_at         timestamptz,
  source          text NOT NULL CHECK (source IN ('purchase', 'manual', 'refund')),
  order_id        uuid,                            -- bought in / refunded from
  order_line_id   uuid,
  line_unit       integer,                         -- which unit of the line (one card each)
  note            text NOT NULL DEFAULT '' CHECK (length(note) <= 1000),
  created_by      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, code_hash)
);
CREATE UNIQUE INDEX gift_cards_line_unit_idx ON gift_cards (store_id, order_line_id, line_unit) WHERE order_line_id IS NOT NULL;
CREATE INDEX gift_cards_list_idx ON gift_cards (store_id, created_at DESC, id);
CREATE INDEX gift_cards_customer_idx ON gift_cards (store_id, customer_id) WHERE customer_id IS NOT NULL;
CREATE INDEX gift_cards_due_idx ON gift_cards (send_at) WHERE sent_at IS NULL AND send_at IS NOT NULL;
CREATE TRIGGER gift_cards_set_updated_at BEFORE UPDATE ON gift_cards FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Every change to a balance (append-only).
CREATE TABLE gift_card_transactions (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  gift_card_id  uuid NOT NULL,
  kind          text NOT NULL CHECK (kind IN ('issue', 'debit', 'credit', 'adjust')),
  amount        bigint NOT NULL,                   -- signed: debits negative
  balance_after bigint NOT NULL CHECK (balance_after >= 0),
  checkout_id   uuid,
  order_id      uuid,
  note          text NOT NULL DEFAULT '',
  actor         text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, gift_card_id) REFERENCES gift_cards (store_id, id)
);
CREATE INDEX gift_card_transactions_card_idx ON gift_card_transactions (store_id, gift_card_id, created_at);
CREATE INDEX gift_card_transactions_checkout_idx ON gift_card_transactions (store_id, checkout_id) WHERE checkout_id IS NOT NULL;
CREATE INDEX gift_card_transactions_order_idx ON gift_card_transactions (store_id, order_id) WHERE order_id IS NOT NULL;

-- Cards the buyer applied ([{id, last4}]); amounts are computed.
ALTER TABLE checkouts ADD COLUMN applied_gift_cards jsonb NOT NULL DEFAULT '[]';

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['gift_cards', 'gift_card_transactions']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd
-- The ledger is append-only: corrections are new rows. Only the order a
-- checkout's debit became is filled in afterwards.
REVOKE UPDATE, DELETE ON gift_card_transactions FROM sooquna_app;
GRANT UPDATE (order_id) ON gift_card_transactions TO sooquna_app;

-- +goose Down
ALTER TABLE checkouts DROP COLUMN applied_gift_cards;
DROP TABLE gift_card_transactions;
DROP TABLE gift_cards;
