-- Customers, segments and storefront customer accounts (specs 10, 01 §4).
-- Customers are never hard-deleted: orders keep pointing at them. Delete is a
-- soft delete, merge points the loser at the winner (merged_into_id) and
-- erasure anonymizes the row in place (erased_at).

-- +goose Up
CREATE TYPE customer_state AS ENUM ('enabled', 'disabled', 'invited', 'declined');

CREATE TABLE customers (
  store_id                 uuid NOT NULL REFERENCES stores (id),
  id                       uuid NOT NULL,
  email                    citext CHECK (email IS NULL OR length(email) BETWEEN 3 AND 254),
  phone                    text CHECK (phone IS NULL OR phone ~ '^\+[1-9][0-9]{6,14}$'), -- E.164
  first_name               text NOT NULL DEFAULT '' CHECK (length(first_name) <= 255),
  last_name                text NOT NULL DEFAULT '' CHECK (length(last_name) <= 255),
  locale                   text NOT NULL DEFAULT '' CHECK (length(locale) <= 16),
  state                    customer_state NOT NULL DEFAULT 'enabled',
  note                     text NOT NULL DEFAULT '' CHECK (length(note) <= 5000),
  tax_exempt               boolean NOT NULL DEFAULT false,
  tax_exemptions           text[] NOT NULL DEFAULT '{}',
  -- Marketing consent: current state here, full history in customer_marketing_consents.
  email_marketing_state    text NOT NULL DEFAULT 'not_subscribed'
                             CHECK (email_marketing_state IN ('not_subscribed', 'pending', 'subscribed', 'unsubscribed')),
  email_opt_in_level       text NOT NULL DEFAULT 'single_opt_in' CHECK (email_opt_in_level IN ('single_opt_in', 'confirmed_opt_in', 'unknown')),
  email_consent_updated_at timestamptz,
  sms_marketing_state      text NOT NULL DEFAULT 'not_subscribed'
                             CHECK (sms_marketing_state IN ('not_subscribed', 'pending', 'subscribed', 'unsubscribed')),
  sms_opt_in_level         text NOT NULL DEFAULT 'single_opt_in' CHECK (sms_opt_in_level IN ('single_opt_in', 'confirmed_opt_in', 'unknown')),
  sms_consent_updated_at   timestamptz,
  -- Order stats, maintained from order events (module 13).
  orders_count             integer NOT NULL DEFAULT 0 CHECK (orders_count >= 0),
  total_spent              bigint NOT NULL DEFAULT 0, -- minor units of currency
  currency                 text NOT NULL,
  first_order_at           timestamptz,
  last_order_at            timestamptz,
  merged_into_id           uuid,
  erased_at                timestamptz,
  created_at               timestamptz NOT NULL DEFAULT now(),
  updated_at               timestamptz NOT NULL DEFAULT now(),
  deleted_at               timestamptz,
  version                  integer NOT NULL DEFAULT 1,
  search_text              text GENERATED ALWAYS AS (lower(first_name || ' ' || last_name || ' ' || coalesce(email::text, '') || ' ' || coalesce(phone, ''))) STORED,
  PRIMARY KEY (store_id, id),
  -- GCC buyers often identify by phone only: one of the two is required.
  CHECK (email IS NOT NULL OR phone IS NOT NULL OR erased_at IS NOT NULL OR deleted_at IS NOT NULL)
);
CREATE UNIQUE INDEX customers_email_key ON customers (store_id, email) WHERE email IS NOT NULL AND deleted_at IS NULL;
CREATE UNIQUE INDEX customers_phone_key ON customers (store_id, phone) WHERE phone IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX customers_created_idx ON customers (store_id, created_at DESC, id) WHERE deleted_at IS NULL;
CREATE INDEX customers_updated_idx ON customers (store_id, updated_at DESC, id) WHERE deleted_at IS NULL;
CREATE INDEX customers_orders_idx ON customers (store_id, orders_count) WHERE deleted_at IS NULL;
CREATE INDEX customers_spent_idx ON customers (store_id, total_spent) WHERE deleted_at IS NULL;
CREATE INDEX customers_last_order_idx ON customers (store_id, last_order_at) WHERE deleted_at IS NULL;
CREATE INDEX customers_first_order_idx ON customers (store_id, first_order_at) WHERE deleted_at IS NULL;
CREATE INDEX customers_email_marketing_idx ON customers (store_id, email_marketing_state) WHERE deleted_at IS NULL;
CREATE INDEX customers_search_idx ON customers USING gin (search_text gin_trgm_ops);
CREATE TRIGGER customers_set_updated_at BEFORE UPDATE ON customers FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE customer_tags (
  store_id    uuid NOT NULL,
  customer_id uuid NOT NULL,
  tag         text NOT NULL CHECK (length(tag) BETWEEN 1 AND 255),
  PRIMARY KEY (store_id, customer_id, tag),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX customer_tags_tag_idx ON customer_tags (store_id, lower(tag), customer_id);

CREATE TABLE customer_addresses (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  customer_id   uuid NOT NULL,
  first_name    text NOT NULL DEFAULT '' CHECK (length(first_name) <= 255),
  last_name     text NOT NULL DEFAULT '' CHECK (length(last_name) <= 255),
  company       text NOT NULL DEFAULT '' CHECK (length(company) <= 255),
  address1      text NOT NULL DEFAULT '' CHECK (length(address1) <= 255),
  address2      text NOT NULL DEFAULT '' CHECK (length(address2) <= 255),
  city          text NOT NULL DEFAULT '' CHECK (length(city) <= 255),
  province_code text NOT NULL DEFAULT '' CHECK (length(province_code) <= 16),
  zip           text NOT NULL DEFAULT '' CHECK (length(zip) <= 32),
  country_code  text NOT NULL CHECK (country_code ~ '^[A-Z]{2}$'),
  phone         text NOT NULL DEFAULT '' CHECK (length(phone) <= 32),
  extra         jsonb NOT NULL DEFAULT '{}', -- country-specific fields (Qatar zone/street/building, KSA short code, ...)
  latitude      numeric(9, 6) CHECK (latitude BETWEEN -90 AND 90),
  longitude     numeric(9, 6) CHECK (longitude BETWEEN -180 AND 180),
  is_default    boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX customer_addresses_customer_idx ON customer_addresses (store_id, customer_id);
CREATE UNIQUE INDEX customer_addresses_default_key ON customer_addresses (store_id, customer_id) WHERE is_default;
CREATE INDEX customer_addresses_city_idx ON customer_addresses (store_id, lower(city), customer_id);
CREATE INDEX customer_addresses_country_idx ON customer_addresses (store_id, country_code, customer_id);
CREATE TRIGGER customer_addresses_set_updated_at BEFORE UPDATE ON customer_addresses FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Append-only consent history (compliance). Erasure may only blank the IP.
CREATE TABLE customer_marketing_consents (
  store_id     uuid NOT NULL,
  id           uuid NOT NULL,
  customer_id  uuid NOT NULL,
  channel      text NOT NULL CHECK (channel IN ('email', 'sms', 'whatsapp')),
  state        text NOT NULL CHECK (state IN ('not_subscribed', 'pending', 'subscribed', 'unsubscribed')),
  opt_in_level text NOT NULL DEFAULT 'single_opt_in' CHECK (opt_in_level IN ('single_opt_in', 'confirmed_opt_in', 'unknown')),
  source       text NOT NULL CHECK (source IN ('checkout', 'account', 'admin', 'import', 'form', 'merge', 'api')),
  ip           inet,
  actor        text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX customer_marketing_consents_customer_idx ON customer_marketing_consents (store_id, customer_id, created_at DESC);

-- Timeline: system events and staff comments.
CREATE TABLE customer_events (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  customer_id uuid NOT NULL,
  kind        text NOT NULL CHECK (kind IN ('event', 'comment')),
  verb        text NOT NULL CHECK (length(verb) BETWEEN 1 AND 64), -- customer.created, address.added, comment, ...
  message     text NOT NULL DEFAULT '' CHECK (length(message) <= 5000),
  data        jsonb NOT NULL DEFAULT '{}',
  author_type text NOT NULL DEFAULT 'system',
  author_id   text NOT NULL DEFAULT '',
  author_name text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  edited_at   timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX customer_events_customer_idx ON customer_events (store_id, customer_id, created_at DESC, id);

CREATE TABLE segments (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  name             text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  query            text NOT NULL CHECK (length(query) BETWEEN 1 AND 4000),
  ast              jsonb, -- parsed query; NULL until first compiled (seeded defaults)
  default_key      text,  -- new | returning | vip | at_risk | email_subscribers | abandoned_checkouts
  last_count       integer,
  last_computed_at timestamptz,
  materialized_at  timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  version          integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, name),
  UNIQUE (store_id, default_key)
);
CREATE TRIGGER segments_set_updated_at BEFORE UPDATE ON segments FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Members of large segments, refreshed nightly (campaigns, discounts).
CREATE TABLE segment_members (
  store_id    uuid NOT NULL,
  segment_id  uuid NOT NULL,
  customer_id uuid NOT NULL,
  PRIMARY KEY (store_id, segment_id, customer_id),
  FOREIGN KEY (store_id, segment_id) REFERENCES segments (store_id, id) ON DELETE CASCADE
);

CREATE TABLE privacy_requests (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  customer_id  uuid NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('export', 'erase')),
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'processing', 'completed', 'cancelled', 'failed')),
  source       text NOT NULL CHECK (source IN ('customer', 'merchant')),
  result       jsonb NOT NULL DEFAULT '{}', -- export: {file}; failure: {error}
  requested_at timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX privacy_requests_status_idx ON privacy_requests (store_id, status, requested_at DESC);

-- ---------- storefront customer accounts (specs 01 §4) ----------

CREATE TABLE customer_settings (
  store_id     uuid PRIMARY KEY REFERENCES stores (id),
  accounts     text NOT NULL DEFAULT 'optional' CHECK (accounts IN ('disabled', 'optional', 'required')),
  login_method text NOT NULL DEFAULT 'passwordless' CHECK (login_method IN ('passwordless', 'classic')),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  version      integer NOT NULL DEFAULT 1
);
CREATE TRIGGER customer_settings_set_updated_at BEFORE UPDATE ON customer_settings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE customer_credentials (
  store_id      uuid NOT NULL,
  customer_id   uuid NOT NULL,
  password_hash text NOT NULL,
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, customer_id),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);

CREATE TABLE customer_otp_challenges (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  email       citext NOT NULL,
  code_hash   bytea NOT NULL,
  attempts    integer NOT NULL DEFAULT 0,
  expires_at  timestamptz NOT NULL,
  consumed_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX customer_otp_challenges_email_idx ON customer_otp_challenges (store_id, email, created_at DESC);

CREATE TABLE customer_sessions (
  store_id     uuid NOT NULL,
  id           uuid NOT NULL,
  customer_id  uuid NOT NULL,
  token_hash   bytea NOT NULL,
  ip           inet,
  user_agent   text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  revoked_at   timestamptz,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, token_hash),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);
CREATE INDEX customer_sessions_customer_idx ON customer_sessions (store_id, customer_id);

-- Google/Apple sign-in for buyers (optional per store; wired with the theme).
CREATE TABLE customer_identities (
  store_id         uuid NOT NULL,
  id               uuid NOT NULL,
  customer_id      uuid NOT NULL,
  provider         text NOT NULL CHECK (provider IN ('google', 'apple')),
  provider_subject text NOT NULL,
  created_at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, provider, provider_subject),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);

-- Account invitations (activation) and classic-mode password resets.
CREATE TABLE customer_tokens (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  customer_id uuid NOT NULL,
  purpose     text NOT NULL CHECK (purpose IN ('activate', 'reset_password')),
  token_hash  bytea NOT NULL,
  expires_at  timestamptz NOT NULL,
  used_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, token_hash),
  FOREIGN KEY (store_id, customer_id) REFERENCES customers (store_id, id)
);

-- ---------- row level security ----------
-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['customers', 'customer_tags', 'customer_addresses', 'customer_marketing_consents', 'customer_events',
    'segments', 'segment_members', 'privacy_requests', 'customer_settings', 'customer_credentials', 'customer_otp_challenges',
    'customer_sessions', 'customer_identities', 'customer_tokens']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Customers are never hard-deleted by the app (orders reference them).
REVOKE DELETE ON customers FROM sooquna_app;
-- Consent history is append-only; erasure may blank the IP address.
REVOKE UPDATE, DELETE ON customer_marketing_consents FROM sooquna_app;
GRANT UPDATE (ip) ON customer_marketing_consents TO sooquna_app;

-- The store context gains the country (default phone region, address forms).
DROP FUNCTION store_context_by_id(uuid);
DROP FUNCTION store_context_by_host(text);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text
    FROM domains_index d JOIN stores s ON s.id = d.store_id WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;

-- ---------- backfill existing stores ----------
INSERT INTO customer_settings (store_id) SELECT id FROM stores ON CONFLICT DO NOTHING;

INSERT INTO segments (store_id, id, name, query, default_key)
SELECT s.id, gen_random_uuid(), d.name, d.query, d.key
FROM stores s CROSS JOIN (VALUES
  ('new', 'New customers', 'number_of_orders = 1'),
  ('returning', 'Returning customers', 'number_of_orders >= 2'),
  ('vip', 'VIP (top 10% spend)', 'amount_spent_percentile >= 90'),
  ('at_risk', 'At risk', 'number_of_orders >= 1 AND last_order_date < -90d'),
  ('email_subscribers', 'Email subscribers', 'email_subscription_status = ''SUBSCRIBED'''),
  ('abandoned_checkouts', 'Abandoned checkouts (30 days)', 'abandoned_checkout_date > -30d')
) AS d (key, name, query)
ON CONFLICT DO NOTHING;

-- +goose Down
DROP FUNCTION store_context_by_host(text);
DROP FUNCTION store_context_by_id(uuid);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development
    FROM domains_index d JOIN stores s ON s.id = d.store_id WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;
DROP TABLE customer_tokens;
DROP TABLE customer_identities;
DROP TABLE customer_sessions;
DROP TABLE customer_otp_challenges;
DROP TABLE customer_credentials;
DROP TABLE customer_settings;
DROP TABLE privacy_requests;
DROP TABLE segment_members;
DROP TABLE segments;
DROP TABLE customer_events;
DROP TABLE customer_marketing_consents;
DROP TABLE customer_addresses;
DROP TABLE customer_tags;
DROP TABLE customers;
DROP TYPE customer_state;
