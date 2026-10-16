-- Public Admin API, Storefront API, custom and partner apps, webhooks (specs 30).

-- +goose Up
-- Partner-built apps used by several stores (unlisted; partner orgs only).
-- Platform-owned: the partner's org manages them.
CREATE TABLE partner_apps (
  id                 uuid PRIMARY KEY,
  org_id             uuid NOT NULL REFERENCES organizations (id),
  name               text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  developer_email    citext NOT NULL,
  app_url            text NOT NULL DEFAULT '',
  client_id          text NOT NULL UNIQUE,
  client_secret_enc  bytea NOT NULL,          -- signs webhooks (HMAC), authenticates the code exchange
  redirect_urls      text[] NOT NULL DEFAULT '{}',
  scopes             text[] NOT NULL DEFAULT '{}',
  api_version        text NOT NULL,
  created_by         uuid,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  version            integer NOT NULL DEFAULT 1
);
CREATE INDEX partner_apps_org_idx ON partner_apps (org_id);
CREATE TRIGGER partner_apps_set_updated_at BEFORE UPDATE ON partner_apps FOR EACH ROW EXECUTE FUNCTION set_updated_at();
REVOKE ALL ON partner_apps FROM sooquna_app, sooquna_readonly;

-- Apps of a store: custom apps it made, and partner apps it installed.
CREATE TABLE apps (
  store_id          uuid NOT NULL REFERENCES stores (id),
  id                uuid NOT NULL,
  kind              text NOT NULL CHECK (kind IN ('custom', 'partner')),
  partner_app_id    uuid,
  name              text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  developer_email   citext,
  scopes            text[] NOT NULL DEFAULT '{}',
  api_version       text NOT NULL,
  client_id         text NOT NULL,
  client_secret_enc bytea,                    -- custom apps: their own secret (partner apps use the partner's)
  status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'uninstalled')),
  installed_by      uuid,
  installed_at      timestamptz NOT NULL DEFAULT now(),
  uninstalled_at    timestamptz,
  created_by        text NOT NULL DEFAULT '',
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  version           integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX apps_partner_idx ON apps (store_id, partner_app_id) WHERE partner_app_id IS NOT NULL AND status = 'active';
CREATE TRIGGER apps_set_updated_at BEFORE UPDATE ON apps FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Access tokens (Admin API, Storefront API): hashed, shown once.
CREATE TABLE api_tokens (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  app_id       uuid NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('admin', 'storefront')),
  prefix       text NOT NULL,
  token_hash   bytea NOT NULL,
  last4        text NOT NULL,
  scopes       text[] NOT NULL DEFAULT '{}',
  created_by   text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz,
  last_used_ip inet,
  revoked_at   timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX api_tokens_hash_idx ON api_tokens (token_hash);
CREATE INDEX api_tokens_app_idx ON api_tokens (store_id, app_id);

-- Partner install: one-time codes the partner exchanges for a token.
CREATE TABLE app_authorization_codes (
  store_id       uuid NOT NULL REFERENCES stores (id),
  code_hash      bytea NOT NULL,
  partner_app_id uuid NOT NULL,
  app_id         uuid NOT NULL,
  scopes         text[] NOT NULL,
  redirect_uri   text NOT NULL,
  expires_at     timestamptz NOT NULL,
  used_at        timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, code_hash)
);
CREATE UNIQUE INDEX app_authorization_codes_hash_idx ON app_authorization_codes (code_hash);

-- Webhook subscriptions: an app's, or the store's own (Settings › Notifications).
CREATE TABLE webhook_subscriptions (
  store_id             uuid NOT NULL REFERENCES stores (id),
  id                   uuid NOT NULL,
  app_id               uuid,
  topic                text NOT NULL,
  endpoint             text NOT NULL CHECK (endpoint ~ '^https://' AND length(endpoint) <= 2048),
  api_version          text NOT NULL,
  fields               text[] NOT NULL DEFAULT '{}',
  metafield_namespaces text[] NOT NULL DEFAULT '{}',
  secret_enc           bytea,                 -- store-level subscriptions sign with their own secret
  status               text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
  failure_since        timestamptz,
  disabled_at          timestamptz,
  created_at           timestamptz NOT NULL DEFAULT now(),
  updated_at           timestamptz NOT NULL DEFAULT now(),
  version              integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX webhook_subscriptions_unique_idx ON webhook_subscriptions (store_id, coalesce(app_id, '00000000-0000-0000-0000-000000000000'::uuid), topic, endpoint);
CREATE INDEX webhook_subscriptions_topic_idx ON webhook_subscriptions (store_id, topic) WHERE status = 'active';
CREATE TRIGGER webhook_subscriptions_set_updated_at BEFORE UPDATE ON webhook_subscriptions FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- One row per delivery attempt, daily partitions, 30 days.
CREATE TABLE webhook_deliveries (
  store_id         uuid NOT NULL,
  created_at       timestamptz NOT NULL DEFAULT now(),
  id               uuid NOT NULL,
  subscription_id  uuid NOT NULL,
  webhook_id       uuid NOT NULL,               -- X-Sooquna-Webhook-Id (same for every attempt)
  event_id         uuid NOT NULL,
  topic            text NOT NULL,
  attempt          integer NOT NULL,
  status_code      integer,
  latency_ms       integer,
  request_headers  jsonb NOT NULL DEFAULT '{}',
  request_body     text NOT NULL DEFAULT '',     -- truncated
  response_body    text NOT NULL DEFAULT '',     -- truncated
  error            text NOT NULL DEFAULT '',
  success          boolean NOT NULL DEFAULT false,
  manual           boolean NOT NULL DEFAULT false,
  PRIMARY KEY (store_id, created_at, id)
) PARTITION BY RANGE (created_at);
CREATE INDEX webhook_deliveries_sub_idx ON webhook_deliveries (store_id, subscription_id, created_at DESC);
CREATE INDEX webhook_deliveries_webhook_idx ON webhook_deliveries (store_id, webhook_id);

-- Sampled API requests (usage and abuse), daily partitions, 30 days.
CREATE TABLE api_request_logs (
  store_id    uuid NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now(),
  id          uuid NOT NULL,
  app_id      uuid,
  surface     text NOT NULL CHECK (surface IN ('admin', 'storefront')),
  api_version text NOT NULL,
  method      text NOT NULL,
  path        text NOT NULL,
  status      integer NOT NULL,
  latency_ms  integer NOT NULL,
  ip          inet,
  PRIMARY KEY (store_id, created_at, id)
) PARTITION BY RANGE (created_at);
CREATE INDEX api_request_logs_app_idx ON api_request_logs (store_id, app_id, created_at DESC);

-- Bulk operations: a resource exported to a JSONL file.
CREATE TABLE bulk_operations (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  app_id       uuid,
  resource     text NOT NULL,
  query        jsonb NOT NULL DEFAULT '{}',
  status       text NOT NULL DEFAULT 'created' CHECK (status IN ('created', 'running', 'completed', 'failed', 'canceled')),
  object_count integer NOT NULL DEFAULT 0,
  file_key     text,
  file_size    bigint,
  error        text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  completed_at timestamptz,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX bulk_operations_app_idx ON bulk_operations (store_id, app_id, created_at DESC);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['apps', 'api_tokens', 'app_authorization_codes', 'webhook_subscriptions', 'webhook_deliveries', 'api_request_logs', 'bulk_operations']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Token and code lookups arrive before the store is known.
-- +goose StatementBegin
CREATE FUNCTION api_token_by_hash(p_hash bytea)
RETURNS TABLE (store_id uuid, id uuid, app_id uuid, kind text, scopes text[], revoked boolean, app_name text, api_version text, last_used_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT t.store_id, t.id, t.app_id, t.kind, t.scopes, t.revoked_at IS NOT NULL OR a.status <> 'active', a.name, a.api_version, t.last_used_at
  FROM api_tokens t JOIN apps a ON a.store_id = t.store_id AND a.id = t.app_id
  WHERE t.token_hash = p_hash
$$;
CREATE FUNCTION app_code_by_hash(p_hash bytea) RETURNS TABLE (store_id uuid, partner_app_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, partner_app_id FROM app_authorization_codes WHERE code_hash = p_hash
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION api_token_by_hash(bytea), app_code_by_hash(bytea) TO sooquna_app;

-- +goose StatementBegin
CREATE FUNCTION ensure_api_log_partitions(from_day date, days int) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  d date;
  t text;
  part text;
BEGIN
  FOREACH t IN ARRAY ARRAY['webhook_deliveries', 'api_request_logs'] LOOP
    FOR i IN 0 .. days - 1 LOOP
      d := from_day + i;
      part := t || '_' || to_char(d, 'YYYYMMDD');
      IF to_regclass(part) IS NULL THEN
        EXECUTE format('CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)', part, t, d, d + 1);
        EXECUTE format('REVOKE ALL ON %I FROM sooquna_app, sooquna_platform, sooquna_readonly', part);
      END IF;
    END LOOP;
  END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION drop_api_log_partitions(keep_days int) RETURNS SETOF text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  part text;
BEGIN
  FOR part IN SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
    WHERE (i.inhparent = 'webhook_deliveries'::regclass AND c.relname < 'webhook_deliveries_' || to_char(now()::date - keep_days, 'YYYYMMDD'))
       OR (i.inhparent = 'api_request_logs'::regclass AND c.relname < 'api_request_logs_' || to_char(now()::date - keep_days, 'YYYYMMDD'))
  LOOP
    EXECUTE format('DROP TABLE %I', part);
    RETURN NEXT part;
  END LOOP;
END;
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION ensure_api_log_partitions(date, int), drop_api_log_partitions(int) TO sooquna_platform;
SELECT ensure_api_log_partitions(now()::date - 2, 10);

-- +goose Down
DROP FUNCTION drop_api_log_partitions(int);
DROP FUNCTION ensure_api_log_partitions(date, int);
DROP FUNCTION app_code_by_hash(bytea);
DROP FUNCTION api_token_by_hash(bytea);
DROP TABLE bulk_operations;
DROP TABLE api_request_logs;
DROP TABLE webhook_deliveries;
DROP TABLE webhook_subscriptions;
DROP TABLE app_authorization_codes;
DROP TABLE api_tokens;
DROP TABLE apps;
DROP TABLE partner_apps;
