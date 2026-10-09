-- Payments (specs 12), phase 2 part: cash on delivery and one gateway
-- (SkipCash, Qatar). Card data never touches us: SkipCash hosts the payment
-- page; we keep attempts, a transactions ledger and the raw webhook log.

-- +goose Up
-- One row per provider a store has set up. Credentials are envelope-encrypted
-- (02/34) and only ever shown masked.
CREATE TABLE payment_providers (
  store_id        uuid NOT NULL REFERENCES stores (id),
  provider        text NOT NULL CHECK (provider IN ('skipcash', 'cod')),
  enabled         boolean NOT NULL DEFAULT false,
  test_mode       boolean NOT NULL DEFAULT true,
  credentials_enc bytea,                        -- JSON, encrypted
  credentials_hint jsonb NOT NULL DEFAULT '{}', -- masked values for the admin
  settings        jsonb NOT NULL DEFAULT '{}',  -- cod: {fee_type, fee, min_total, max_total, instructions}
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, provider)
);
CREATE TRIGGER payment_providers_set_updated_at BEFORE UPDATE ON payment_providers FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE payment_attempt_status AS ENUM ('pending', 'authorized', 'captured', 'failed', 'cancelled', 'expired');
CREATE TABLE payment_attempts (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  checkout_id     uuid NOT NULL,
  checkout_token  text NOT NULL,
  provider        text NOT NULL,
  method          text NOT NULL,                -- cod | card
  amount          bigint NOT NULL CHECK (amount >= 0),
  currency        text NOT NULL,
  status          payment_attempt_status NOT NULL DEFAULT 'pending',
  test            boolean NOT NULL DEFAULT false,
  gateway_ref     text,                         -- SkipCash payment id
  gateway_session jsonb NOT NULL DEFAULT '{}',  -- pay URL, … (no card data)
  failure_code    text,
  failure_message text,
  idempotency_key text NOT NULL,                -- checkout token + attempt number
  order_id        uuid,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, idempotency_key)
);
CREATE UNIQUE INDEX payment_attempts_ref_idx ON payment_attempts (store_id, provider, gateway_ref) WHERE gateway_ref IS NOT NULL;
CREATE INDEX payment_attempts_checkout_idx ON payment_attempts (store_id, checkout_id, created_at DESC);
CREATE INDEX payment_attempts_pending_idx ON payment_attempts (created_at) WHERE status = 'pending' AND method <> 'cod';
CREATE TRIGGER payment_attempts_set_updated_at BEFORE UPDATE ON payment_attempts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The money ledger of an order (13 shows it; refunds add rows).
CREATE TYPE payment_txn_kind AS ENUM ('authorization', 'capture', 'sale', 'void', 'refund', 'chargeback', 'chargeback_reversal', 'change');
CREATE TYPE payment_txn_status AS ENUM ('pending', 'success', 'failure', 'error');
CREATE TABLE payment_transactions (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  order_id        uuid NOT NULL,
  parent_id       uuid,
  attempt_id      uuid,
  kind            payment_txn_kind NOT NULL,
  status          payment_txn_status NOT NULL,
  provider        text NOT NULL,
  method          text NOT NULL,
  amount          bigint NOT NULL CHECK (amount >= 0),
  currency        text NOT NULL,
  gateway_ref     text,
  error_code      text,
  receipt         jsonb NOT NULL DEFAULT '{}', -- gateway response, redacted
  test            boolean NOT NULL DEFAULT false,
  actor           text NOT NULL DEFAULT '',
  idempotency_key text,
  processed_at    timestamptz NOT NULL DEFAULT now(),
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, idempotency_key)
);
CREATE INDEX payment_transactions_order_idx ON payment_transactions (store_id, order_id, created_at);

-- Raw inbound webhooks (90-day retention): verified first, then processed.
CREATE TABLE gateway_webhook_events (
  id           uuid PRIMARY KEY,
  store_id     uuid NOT NULL REFERENCES stores (id), -- from the webhook URL
  provider     text NOT NULL,
  event_id     text NOT NULL,
  signature_ok boolean NOT NULL,
  payload      jsonb NOT NULL,
  processed_at timestamptz,
  error        text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (provider, event_id)
);
CREATE INDEX gateway_webhook_events_age_idx ON gateway_webhook_events (created_at);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['payment_providers', 'payment_attempts', 'payment_transactions', 'gateway_webhook_events']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd
-- The ledger is append-only: corrections are new rows.
REVOKE UPDATE, DELETE ON payment_transactions FROM sooquna_app;
-- Webhooks are written by the platform role (they arrive without a session).

-- +goose Down
DROP TABLE gateway_webhook_events;
DROP TABLE payment_transactions;
DROP TYPE payment_txn_status;
DROP TYPE payment_txn_kind;
DROP TABLE payment_attempts;
DROP TYPE payment_attempt_status;
DROP TABLE payment_providers;
