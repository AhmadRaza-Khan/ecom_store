-- Analytics (specs 26): first-party storefront events and sessions, order
-- facts from the order tables, daily rollups the reports read, the cookie
-- banner, and customer-event integrations (pixels and server-side events).

-- +goose Up
CREATE TABLE analytics_settings (
  store_id        uuid PRIMARY KEY REFERENCES stores (id),
  -- Cookie banner: never | regions (EU, UK, Switzerland, as Sooquna) | always.
  consent_banner  text NOT NULL DEFAULT 'regions' CHECK (consent_banner IN ('never', 'regions', 'always')),
  retention_days  integer NOT NULL DEFAULT 395 CHECK (retention_days BETWEEN 30 AND 760),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1
);
CREATE TRIGGER analytics_settings_set_updated_at BEFORE UPDATE ON analytics_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Raw behavioural events, one partition per day (dropped after retention).
CREATE TABLE analytics_events (
  store_id      uuid NOT NULL,
  ts            timestamptz NOT NULL,
  id            uuid NOT NULL,
  session_id    uuid NOT NULL,
  visitor_id    uuid,                  -- NULL without analytics consent
  type          text NOT NULL,         -- page_viewed, product_viewed, product_added_to_cart, checkout_started, checkout_completed, search_submitted, web_vitals…
  path          text NOT NULL DEFAULT '',
  page_type     text NOT NULL DEFAULT '',
  product_id    uuid,
  variant_id    uuid,
  collection_id uuid,
  search_query  text,
  quantity      integer,
  value         bigint,                -- minor units
  currency      text,
  data          jsonb NOT NULL DEFAULT '{}',
  PRIMARY KEY (store_id, ts, id)
) PARTITION BY RANGE (ts);
CREATE INDEX analytics_events_session_idx ON analytics_events (store_id, session_id, ts);
CREATE INDEX analytics_events_type_idx ON analytics_events (store_id, type, ts);

CREATE TABLE analytics_sessions (
  store_id       uuid NOT NULL REFERENCES stores (id),
  id             uuid NOT NULL,
  visitor_id     uuid,
  started_at     timestamptz NOT NULL,
  last_seen_at   timestamptz NOT NULL,
  day            date NOT NULL,          -- store time zone
  landing_path   text NOT NULL DEFAULT '',
  referrer       text NOT NULL DEFAULT '',
  referrer_host  text NOT NULL DEFAULT '',
  utm_source     text NOT NULL DEFAULT '',
  utm_medium     text NOT NULL DEFAULT '',
  utm_campaign   text NOT NULL DEFAULT '',
  utm_term       text NOT NULL DEFAULT '',
  utm_content    text NOT NULL DEFAULT '',
  channel        text NOT NULL DEFAULT 'direct', -- direct | organic_search | paid_search | social | paid_social | email | whatsapp | referral | sms
  device         text NOT NULL DEFAULT '',       -- desktop | mobile | tablet
  browser        text NOT NULL DEFAULT '',
  os             text NOT NULL DEFAULT '',
  country        text NOT NULL DEFAULT '',
  city           text NOT NULL DEFAULT '',
  locale         text NOT NULL DEFAULT '',
  is_returning   boolean NOT NULL DEFAULT false,
  pageviews      integer NOT NULL DEFAULT 0,
  events         integer NOT NULL DEFAULT 0,
  added_to_cart  boolean NOT NULL DEFAULT false,
  reached_checkout boolean NOT NULL DEFAULT false,
  converted      boolean NOT NULL DEFAULT false,
  order_id       uuid,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX analytics_sessions_day_idx ON analytics_sessions (store_id, day);
CREATE INDEX analytics_sessions_seen_idx ON analytics_sessions (store_id, last_seen_at DESC);

-- The visitor's session travels with the checkout to the order (attribution).
ALTER TABLE checkouts ADD COLUMN analytics_session uuid;

-- Order facts (exact: rebuilt from the orders tables on every order event).
CREATE TABLE fact_orders (
  store_id         uuid NOT NULL REFERENCES stores (id),
  order_id         uuid NOT NULL,
  processed_at     timestamptz NOT NULL,
  day              date NOT NULL,          -- store time zone
  name             text NOT NULL,
  source           text NOT NULL,          -- web | draft | api | pos
  customer_id      uuid,
  first_order      boolean NOT NULL DEFAULT false,
  currency         text NOT NULL,
  gross            bigint NOT NULL,        -- line prices before discounts
  discounts        bigint NOT NULL,
  returns          bigint NOT NULL,        -- refunded line value
  net              bigint NOT NULL,        -- gross - discounts - returns
  shipping         bigint NOT NULL,
  tax              bigint NOT NULL,
  total            bigint NOT NULL,        -- net + shipping + tax (what the store keeps after refunds)
  refunded         bigint NOT NULL DEFAULT 0,
  units            integer NOT NULL,
  payment_method   text NOT NULL DEFAULT '',
  financial_status text NOT NULL DEFAULT '',
  fulfilled_at     timestamptz,
  delivered_at     timestamptz,
  cancelled        boolean NOT NULL DEFAULT false,
  country          text NOT NULL DEFAULT '',
  city             text NOT NULL DEFAULT '',
  session_id       uuid,
  channel          text NOT NULL DEFAULT '',
  utm_source       text NOT NULL DEFAULT '',
  utm_medium       text NOT NULL DEFAULT '',
  utm_campaign     text NOT NULL DEFAULT '',
  discount_codes   text[] NOT NULL DEFAULT '{}',
  staff            text NOT NULL DEFAULT '',
  courier          text NOT NULL DEFAULT '',
  updated_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, order_id)
);
CREATE INDEX fact_orders_day_idx ON fact_orders (store_id, day);

CREATE TABLE fact_order_lines (
  store_id     uuid NOT NULL,
  order_id     uuid NOT NULL,
  line_id      uuid NOT NULL,
  day          date NOT NULL,
  product_id   uuid,
  variant_id   uuid,
  title        text NOT NULL,
  variant      text NOT NULL DEFAULT '',
  sku          text NOT NULL DEFAULT '',
  vendor       text NOT NULL DEFAULT '',
  product_type text NOT NULL DEFAULT '',
  quantity     integer NOT NULL,
  refunded     integer NOT NULL DEFAULT 0,
  gross        bigint NOT NULL,
  discount     bigint NOT NULL,
  returns      bigint NOT NULL DEFAULT 0,
  net          bigint NOT NULL,
  tax          bigint NOT NULL,
  cost         bigint,                  -- unit cost × units, when known
  cancelled    boolean NOT NULL DEFAULT false,
  PRIMARY KEY (store_id, order_id, line_id),
  FOREIGN KEY (store_id, order_id) REFERENCES fact_orders (store_id, order_id) ON DELETE CASCADE
);
CREATE INDEX fact_order_lines_day_idx ON fact_order_lines (store_id, day);
CREATE INDEX fact_order_lines_product_idx ON fact_order_lines (store_id, product_id, day);

CREATE TABLE fact_refunds (
  store_id   uuid NOT NULL,
  refund_id  uuid NOT NULL,
  order_id   uuid NOT NULL,
  day        date NOT NULL,
  amount     bigint NOT NULL,
  lines      bigint NOT NULL,          -- line value returned
  shipping   bigint NOT NULL,
  units      integer NOT NULL,
  PRIMARY KEY (store_id, refund_id)
);
CREATE INDEX fact_refunds_day_idx ON fact_refunds (store_id, day);

-- Daily rollups (store time zone), rebuilt for touched days.
CREATE TABLE rollup_daily_sales (
  store_id        uuid NOT NULL REFERENCES stores (id),
  day             date NOT NULL,
  orders          integer NOT NULL,
  gross           bigint NOT NULL,
  discounts       bigint NOT NULL,
  returns         bigint NOT NULL,
  net             bigint NOT NULL,
  shipping        bigint NOT NULL,
  tax             bigint NOT NULL,
  total           bigint NOT NULL,
  units           integer NOT NULL,
  customers       integer NOT NULL,
  new_customers   integer NOT NULL,
  PRIMARY KEY (store_id, day)
);

CREATE TABLE rollup_daily_traffic (
  store_id         uuid NOT NULL REFERENCES stores (id),
  day              date NOT NULL,
  sessions         integer NOT NULL,
  visitors         integer NOT NULL,
  pageviews        integer NOT NULL,
  added_to_cart    integer NOT NULL,
  reached_checkout integer NOT NULL,
  converted        integer NOT NULL,
  returning_sessions integer NOT NULL,
  PRIMARY KEY (store_id, day)
);

CREATE TABLE rollup_product_daily (
  store_id   uuid NOT NULL REFERENCES stores (id),
  day        date NOT NULL,
  product_id uuid NOT NULL,
  views      integer NOT NULL DEFAULT 0,
  added      integer NOT NULL DEFAULT 0,
  orders     integer NOT NULL DEFAULT 0,
  units      integer NOT NULL DEFAULT 0,
  sales      bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, day, product_id)
);

-- Customer events integrations: pixels configured by id, server-side
-- conversions with an encrypted token, custom pixels in a sandbox.
CREATE TABLE customer_event_integrations (
  store_id    uuid NOT NULL REFERENCES stores (id),
  provider    text NOT NULL CHECK (provider IN ('ga4', 'google_ads', 'meta', 'tiktok', 'snapchat')),
  enabled     boolean NOT NULL DEFAULT false,
  config      jsonb NOT NULL DEFAULT '{}',   -- public ids (measurement id, pixel id, conversion label…)
  credentials bytea,                         -- keyring-encrypted server-side token / API secret
  last_error  text NOT NULL DEFAULT '',
  updated_at  timestamptz NOT NULL DEFAULT now(),
  version     integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, provider)
);
CREATE TRIGGER customer_event_integrations_set_updated_at BEFORE UPDATE ON customer_event_integrations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE custom_pixels (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
  code       text NOT NULL CHECK (length(code) <= 50000),
  enabled    boolean NOT NULL DEFAULT false,
  analytics  boolean NOT NULL DEFAULT true,  -- needs analytics consent
  marketing  boolean NOT NULL DEFAULT true,  -- needs marketing consent
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE TRIGGER custom_pixels_set_updated_at BEFORE UPDATE ON custom_pixels FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Server-side conversion sends (one per order and provider; dedupe by event id).
CREATE TABLE conversion_events (
  store_id   uuid NOT NULL REFERENCES stores (id),
  provider   text NOT NULL,
  event_id   text NOT NULL,
  order_id   uuid,
  status     text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'sent', 'failed', 'skipped')),
  error      text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  sent_at    timestamptz,
  PRIMARY KEY (store_id, provider, event_id)
);

-- Scheduled report emails.
CREATE TABLE report_schedules (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  report     text NOT NULL,
  params     jsonb NOT NULL DEFAULT '{}',
  frequency  text NOT NULL CHECK (frequency IN ('daily', 'weekly', 'monthly')),
  recipients text[] NOT NULL,
  locale     text NOT NULL DEFAULT 'en',
  next_run_at timestamptz NOT NULL,
  last_run_at timestamptz,
  created_by text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX report_schedules_due_idx ON report_schedules (next_run_at);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['analytics_settings', 'analytics_events', 'analytics_sessions', 'fact_orders', 'fact_order_lines', 'fact_refunds',
    'rollup_daily_sales', 'rollup_daily_traffic', 'rollup_product_daily', 'customer_event_integrations', 'custom_pixels', 'conversion_events',
    'report_schedules']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION ensure_analytics_partitions(from_day date, days int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  d date;
  part text;
BEGIN
  FOR i IN 0 .. days - 1 LOOP
    d := from_day + i;
    part := 'analytics_events_' || to_char(d, 'YYYYMMDD');
    IF to_regclass(part) IS NULL THEN
      EXECUTE format('CREATE TABLE %I PARTITION OF analytics_events FOR VALUES FROM (%L) TO (%L)', part, d, d + 1);
      EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
    END IF;
  END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION drop_analytics_partitions(keep_days int) RETURNS SETOF text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  part text;
BEGIN
  FOR part IN SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
    WHERE i.inhparent = 'analytics_events'::regclass AND c.relname < 'analytics_events_' || to_char(now()::date - keep_days, 'YYYYMMDD')
  LOOP
    EXECUTE format('DROP TABLE %I', part);
    RETURN NEXT part;
  END LOOP;
END;
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION ensure_analytics_partitions(date, int), drop_analytics_partitions(int) TO sooquna_platform;
SELECT ensure_analytics_partitions(now()::date - 2, 10);

-- +goose Down
DROP FUNCTION drop_analytics_partitions(int);
DROP FUNCTION ensure_analytics_partitions(date, int);
DROP TABLE report_schedules;
DROP TABLE conversion_events;
DROP TABLE custom_pixels;
DROP TABLE customer_event_integrations;
DROP TABLE rollup_product_daily;
DROP TABLE rollup_daily_traffic;
DROP TABLE rollup_daily_sales;
DROP TABLE fact_refunds;
DROP TABLE fact_order_lines;
DROP TABLE fact_orders;
ALTER TABLE checkouts DROP COLUMN analytics_session;
DROP TABLE analytics_sessions;
DROP TABLE analytics_events;
DROP TABLE analytics_settings;
