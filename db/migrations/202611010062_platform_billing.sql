-- Platform billing (specs 29): Sooquna collects its subscriptions with
-- SkipCash recurring payments. The first payment of a plan is made on
-- SkipCash's page; SkipCash then charges the card every period and calls
-- /hooks/billing/skipcash for each charge. Invoices are numbered without
-- gaps when issued and never change afterwards (a refund is recorded
-- against them, a mistake voids them). Everything here is platform data
-- (sooquna_platform), never visible to the app role.

-- +goose Up
ALTER TABLE subscriptions
  ADD COLUMN gateway text CHECK (gateway IN ('skipcash', 'bank_transfer', 'manual')),
  ADD COLUMN gateway_subscription_ref text,     -- SkipCash RecurringSubscriptionId
  ADD COLUMN card_brand text,
  ADD COLUMN card_last4 text,
  ADD COLUMN last_paid_at timestamptz,
  ADD COLUMN past_due_since timestamptz,        -- the first unpaid due date (dunning counts from here)
  ADD COLUMN dunning_step integer NOT NULL DEFAULT 0,
  ADD COLUMN frozen_at timestamptz,
  ADD COLUMN cancel_requested_at timestamptz,
  ADD COLUMN gateway_cancelled_at timestamptz,
  ADD COLUMN cancelled_at timestamptz,
  ADD COLUMN promo_code citext REFERENCES promo_codes (code);
ALTER TABLE subscriptions ALTER COLUMN billing_currency SET DEFAULT 'QAR';
UPDATE subscriptions SET billing_currency = 'QAR';
-- The free trial is a month (30 days): stores on a trial get the longer one.
UPDATE subscriptions SET trial_ends_at = created_at + interval '30 days', current_period_end = created_at + interval '30 days', trial_reminders_sent = 0
  WHERE status = 'trialing' AND trial_ends_at < created_at + interval '30 days';
CREATE UNIQUE INDEX subscriptions_gateway_ref_idx ON subscriptions (gateway_subscription_ref) WHERE gateway_subscription_ref IS NOT NULL;
CREATE INDEX subscriptions_due_idx ON subscriptions (current_period_end) WHERE status IN ('active', 'past_due');

-- Sooquna's own SkipCash account, managed in the ops console: credentials
-- for the sandbox and for production (encrypted with the keyring), and
-- which one is in use. Environment variables are the fallback.
CREATE TABLE billing_gateway_settings (
  gateway     text PRIMARY KEY CHECK (gateway IN ('skipcash')),
  mode        text NOT NULL DEFAULT 'sandbox' CHECK (mode IN ('sandbox', 'live')),
  sandbox_enc bytea,
  live_enc    bytea,
  updated_by  text NOT NULL DEFAULT '',
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- Who Sooquna bills: one profile per organization (invoices copy it when issued).
CREATE TABLE billing_accounts (
  org_id        uuid PRIMARY KEY REFERENCES organizations (id),
  billing_email text NOT NULL DEFAULT '',
  legal_name    text NOT NULL DEFAULT '' CHECK (length(legal_name) <= 200),
  tax_id        text NOT NULL DEFAULT '' CHECK (length(tax_id) <= 60),
  address       jsonb NOT NULL DEFAULT '{}',
  phone         text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER billing_accounts_set_updated_at BEFORE UPDATE ON billing_accounts FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Invoice numbers: one counter, taken in the transaction that issues the
-- invoice, so numbers have no gaps (SQ-000001, SQ-000002…).
CREATE TABLE platform_invoice_counter (
  id   integer PRIMARY KEY DEFAULT 1 CHECK (id = 1),
  last bigint NOT NULL DEFAULT 0
);
INSERT INTO platform_invoice_counter (id, last) VALUES (1, 0);

CREATE TYPE platform_invoice_status AS ENUM ('draft', 'open', 'paid', 'void', 'uncollectible');
CREATE TABLE platform_invoices (
  id              uuid PRIMARY KEY,
  number          text UNIQUE,                    -- set when issued
  org_id          uuid REFERENCES organizations (id),          -- stores made before organizations have none
  store_id        uuid NOT NULL REFERENCES stores (id),
  subscription_id uuid REFERENCES subscriptions (id),
  plan_id         uuid REFERENCES plans (id),
  kind            text NOT NULL CHECK (kind IN ('subscription', 'renewal', 'manual')),
  period_start    timestamptz,
  period_end      timestamptz,
  currency        char(3) NOT NULL,
  lines           jsonb NOT NULL DEFAULT '[]',    -- [{description, quantity, unit_minor, amount_minor, kind}]
  subtotal_minor  bigint NOT NULL CHECK (subtotal_minor >= 0),
  discount_minor  bigint NOT NULL DEFAULT 0 CHECK (discount_minor >= 0),
  credit_minor    bigint NOT NULL DEFAULT 0 CHECK (credit_minor >= 0),
  tax_minor       bigint NOT NULL DEFAULT 0 CHECK (tax_minor >= 0),
  total_minor     bigint NOT NULL CHECK (total_minor >= 0),
  refunded_minor  bigint NOT NULL DEFAULT 0 CHECK (refunded_minor >= 0 AND refunded_minor <= total_minor),
  status          platform_invoice_status NOT NULL DEFAULT 'draft',
  bill_to         jsonb NOT NULL DEFAULT '{}',    -- the billing profile and store when issued
  issued_at       timestamptz,
  due_at          timestamptz,
  paid_at         timestamptz,
  voided_at       timestamptz,
  void_reason     text,
  attempts        integer NOT NULL DEFAULT 0,
  next_attempt_at timestamptz,
  note            text NOT NULL DEFAULT '',
  created_by      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  CHECK (total_minor = subtotal_minor - discount_minor - credit_minor + tax_minor),
  CHECK ((status = 'draft') = (number IS NULL))
);
-- One renewal invoice per subscription period (a webhook delivered twice can't bill twice).
CREATE UNIQUE INDEX platform_invoices_renewal_idx ON platform_invoices (subscription_id, period_start) WHERE kind = 'renewal';
CREATE INDEX platform_invoices_store_idx ON platform_invoices (store_id, created_at DESC);
CREATE INDEX platform_invoices_status_idx ON platform_invoices (status, due_at);
CREATE TRIGGER platform_invoices_set_updated_at BEFORE UPDATE ON platform_invoices FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose StatementBegin
-- An issued invoice never changes: only its payment state moves on.
CREATE FUNCTION platform_invoice_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.number IS NOT NULL AND (
       NEW.number IS DISTINCT FROM OLD.number OR NEW.lines IS DISTINCT FROM OLD.lines
    OR NEW.subtotal_minor <> OLD.subtotal_minor OR NEW.discount_minor <> OLD.discount_minor
    OR NEW.credit_minor <> OLD.credit_minor OR NEW.tax_minor <> OLD.tax_minor OR NEW.total_minor <> OLD.total_minor
    OR NEW.currency <> OLD.currency OR NEW.store_id <> OLD.store_id OR NEW.org_id <> OLD.org_id
    OR NEW.bill_to IS DISTINCT FROM OLD.bill_to OR NEW.issued_at IS DISTINCT FROM OLD.issued_at
    OR NEW.period_start IS DISTINCT FROM OLD.period_start OR NEW.period_end IS DISTINCT FROM OLD.period_end) THEN
    RAISE EXCEPTION 'platform invoice % is issued and can''t change', OLD.number USING ERRCODE = 'check_violation';
  END IF;
  IF OLD.status IN ('paid', 'void') AND NEW.status <> OLD.status THEN
    RAISE EXCEPTION 'platform invoice % is % and can''t become %', OLD.number, OLD.status, NEW.status USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER platform_invoices_immutable BEFORE UPDATE ON platform_invoices FOR EACH ROW EXECUTE FUNCTION platform_invoice_immutable();

-- A hosted SkipCash page the merchant was sent to (subscribe, change plan,
-- pay what's owed, or update the card).
CREATE TABLE billing_checkouts (
  id                 uuid PRIMARY KEY,
  store_id           uuid NOT NULL REFERENCES stores (id),
  org_id             uuid REFERENCES organizations (id),
  subscription_id    uuid NOT NULL REFERENCES subscriptions (id),
  invoice_id         uuid REFERENCES platform_invoices (id),
  plan_id            uuid NOT NULL REFERENCES plans (id),
  kind               text NOT NULL CHECK (kind IN ('subscribe', 'change_plan', 'reactivate', 'update_card')),
  gateway            text NOT NULL,
  gateway_ref        text,                      -- SkipCash payment id
  pay_url            text,
  amount_minor       bigint NOT NULL,           -- what SkipCash charges each period
  first_amount_minor bigint NOT NULL,           -- what is charged now
  currency           char(3) NOT NULL,
  credit_minor       bigint NOT NULL DEFAULT 0, -- unused time of the old plan and account credits applied
  promo_code         citext,
  replaces_ref       text,                      -- the recurring subscription this one replaces
  replaced_cancelled_at timestamptz,           -- when that one was cancelled at the gateway
  status             text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'paid', 'failed', 'cancelled', 'expired')),
  failure_reason     text NOT NULL DEFAULT '',
  created_by         uuid,
  created_at         timestamptz NOT NULL DEFAULT now(),
  completed_at       timestamptz
);
CREATE UNIQUE INDEX billing_checkouts_ref_idx ON billing_checkouts (gateway, gateway_ref) WHERE gateway_ref IS NOT NULL;
CREATE INDEX billing_checkouts_store_idx ON billing_checkouts (store_id, created_at DESC);

CREATE TABLE platform_payments (
  id             uuid PRIMARY KEY,
  invoice_id     uuid REFERENCES platform_invoices (id),
  store_id       uuid NOT NULL REFERENCES stores (id),
  org_id         uuid REFERENCES organizations (id),
  gateway        text NOT NULL,
  ref            text NOT NULL,                 -- SkipCash payment id, bank reference…
  kind           text NOT NULL DEFAULT 'charge' CHECK (kind IN ('charge', 'refund')),
  amount_minor   bigint NOT NULL CHECK (amount_minor >= 0),
  currency       char(3) NOT NULL,
  status         text NOT NULL CHECK (status IN ('pending', 'paid', 'failed', 'refunded')),
  failure_reason text NOT NULL DEFAULT '',
  card_brand     text,
  card_last4     text,
  recurring_ref  text,
  raw            jsonb NOT NULL DEFAULT '{}',
  created_by     text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  UNIQUE (gateway, ref, kind)
);
CREATE INDEX platform_payments_store_idx ON platform_payments (store_id, created_at DESC);
CREATE INDEX platform_payments_created_idx ON platform_payments (created_at) WHERE status = 'paid';
CREATE TRIGGER platform_payments_set_updated_at BEFORE UPDATE ON platform_payments FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Every billing state change, for the store's billing timeline (merchant and ops).
CREATE TABLE billing_events (
  id         uuid PRIMARY KEY,
  store_id   uuid NOT NULL REFERENCES stores (id),
  kind       text NOT NULL,
  data       jsonb NOT NULL DEFAULT '{}',
  actor      text NOT NULL DEFAULT 'system',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX billing_events_store_idx ON billing_events (store_id, created_at DESC);

-- SkipCash webhooks as received (kept 90 days for support).
CREATE TABLE billing_webhooks (
  id           uuid PRIMARY KEY,
  gateway      text NOT NULL,
  payment_ref  text NOT NULL DEFAULT '',
  status_id    integer,
  signature_ok boolean NOT NULL,
  body         jsonb NOT NULL,
  result       text NOT NULL DEFAULT '',
  received_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX billing_webhooks_received_idx ON billing_webhooks (received_at DESC);

-- Daily usage per store (plan meters and history).
CREATE TABLE usage_records (
  store_id   uuid NOT NULL REFERENCES stores (id),
  metric     text NOT NULL,
  period_day date NOT NULL,
  quantity   bigint NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, metric, period_day)
);

-- Partner earnings accrue once per paid invoice.
CREATE UNIQUE INDEX partner_earnings_invoice_idx ON partner_earnings (platform_invoice_id) WHERE platform_invoice_id IS NOT NULL;

REVOKE ALL ON billing_gateway_settings, billing_accounts, platform_invoice_counter, platform_invoices, billing_checkouts, platform_payments,
  billing_events, billing_webhooks, usage_records FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP INDEX partner_earnings_invoice_idx;
DROP TABLE usage_records;
DROP TABLE billing_webhooks;
DROP TABLE billing_events;
DROP TABLE platform_payments;
DROP TABLE billing_checkouts;
DROP TRIGGER platform_invoices_immutable ON platform_invoices;
DROP FUNCTION platform_invoice_immutable();
DROP TABLE platform_invoices;
DROP TYPE platform_invoice_status;
DROP TABLE platform_invoice_counter;
DROP TABLE billing_accounts;
DROP TABLE billing_gateway_settings;
DROP INDEX subscriptions_due_idx;
DROP INDEX subscriptions_gateway_ref_idx;
ALTER TABLE subscriptions ALTER COLUMN billing_currency SET DEFAULT 'USD';
ALTER TABLE subscriptions DROP COLUMN promo_code, DROP COLUMN cancelled_at, DROP COLUMN gateway_cancelled_at,
  DROP COLUMN cancel_requested_at, DROP COLUMN frozen_at, DROP COLUMN dunning_step, DROP COLUMN past_due_since,
  DROP COLUMN last_paid_at, DROP COLUMN card_last4, DROP COLUMN card_brand, DROP COLUMN gateway_subscription_ref, DROP COLUMN gateway;
