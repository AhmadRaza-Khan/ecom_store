-- Domains & SSL (specs 22): each store's platform subdomain and connected
-- custom domains, with DNS / certificate status. domains_index (02) stays
-- the global hostname -> store map the storefront resolves with; it holds
-- verified hosts only.

-- +goose Up
CREATE TABLE domains (
  store_id            uuid NOT NULL REFERENCES stores (id),
  id                  uuid NOT NULL,
  hostname            text NOT NULL CHECK (hostname = lower(hostname) AND hostname !~ '[:/ ]' AND hostname !~ '\.$'),
  kind                text NOT NULL CHECK (kind IN ('platform', 'custom', 'purchased')),
  is_primary          boolean NOT NULL DEFAULT false,
  redirect_to_primary boolean NOT NULL DEFAULT true,
  market_id           uuid,                          -- markets (28)
  verification_token  text NOT NULL,
  needs_txt           boolean NOT NULL DEFAULT false, -- connected to another store: TXT proof required
  verified_at         timestamptz,
  dns_status          text NOT NULL DEFAULT 'pending' CHECK (dns_status IN ('pending', 'ok', 'misconfigured', 'proxied', 'moved')),
  ssl_status          text NOT NULL DEFAULT 'pending' CHECK (ssl_status IN ('pending', 'active', 'failed', 'expiring')),
  ssl_expires_at      timestamptz,
  last_checked_at     timestamptz,
  last_error          text NOT NULL DEFAULT '',
  dns_found           jsonb NOT NULL DEFAULT '{}',   -- what the last check saw (wizard: found vs expected)
  misconfigured_since timestamptz,                   -- DNS left us: disconnect after 7 days
  reserved_until      timestamptz,                   -- old platform handle, redirects until then
  created_by          uuid,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  version             integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, hostname)
);
CREATE UNIQUE INDEX domains_one_primary_idx ON domains (store_id) WHERE is_primary;
CREATE INDEX domains_checks_idx ON domains (last_checked_at) WHERE kind <> 'platform';
CREATE TRIGGER domains_set_updated_at BEFORE UPDATE ON domains FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE domain_check_logs (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  domain_id  uuid NOT NULL,
  checked_at timestamptz NOT NULL DEFAULT now(),
  result     jsonb NOT NULL,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, domain_id) REFERENCES domains (store_id, id) ON DELETE CASCADE
);
CREATE INDEX domain_check_logs_domain_idx ON domain_check_logs (store_id, domain_id, checked_at DESC);
CREATE INDEX domain_check_logs_age_idx ON domain_check_logs (checked_at);

-- Existing platform hosts (provisioning put them in domains_index).
INSERT INTO domains (store_id, id, hostname, kind, is_primary, verification_token, verified_at, dns_status, ssl_status, created_at)
SELECT store_id, gen_random_uuid(), hostname, 'platform', is_primary, md5(random()::text || hostname), created_at, 'ok', 'active', created_at
  FROM domains_index;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['domains', 'domain_check_logs']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Routing extras: hosts that serve the store without redirecting to the
-- primary (market domains, "no redirect"), and old platform handles that
-- only redirect until they expire.
ALTER TABLE domains_index
  ADD COLUMN redirect   boolean NOT NULL DEFAULT true,
  ADD COLUMN expires_at timestamptz;

-- Handles change at most every 30 days (22 §1).
ALTER TABLE stores ADD COLUMN handle_changed_at timestamptz;

DROP FUNCTION store_context_by_id(uuid);
DROP FUNCTION store_context_by_host(text);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text, primary_host text,
               no_redirect_hosts text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text,
         coalesce((SELECT d.hostname FROM domains_index d WHERE d.store_id = s.id AND d.is_primary), ''),
         coalesce((SELECT array_agg(d.hostname ORDER BY d.hostname) FROM domains_index d WHERE d.store_id = s.id AND NOT d.redirect), '{}')
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text, primary_host text,
               no_redirect_hosts text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text,
         coalesce((SELECT p.hostname FROM domains_index p WHERE p.store_id = s.id AND p.is_primary), ''),
         coalesce((SELECT array_agg(n.hostname ORDER BY n.hostname) FROM domains_index n WHERE n.store_id = s.id AND NOT n.redirect), '{}')
    FROM domains_index d JOIN stores s ON s.id = d.store_id
   WHERE d.hostname = p_hostname AND (d.expires_at IS NULL OR d.expires_at > now());
$$;
-- Which store (if any) serves a host: the domain manager's check for
-- hosts connected elsewhere, and the TLS ask endpoint.
CREATE FUNCTION domain_owner(p_hostname text)
RETURNS TABLE (store_id uuid, status store_status)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT d.store_id, s.status FROM domains_index d JOIN stores s ON s.id = d.store_id
   WHERE d.hostname = p_hostname AND (d.expires_at IS NULL OR d.expires_at > now());
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text), domain_owner(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text), domain_owner(text) TO sooquna_app, sooquna_platform;

-- +goose Down
DROP FUNCTION domain_owner(text);
DROP FUNCTION store_context_by_id(uuid);
DROP FUNCTION store_context_by_host(text);
-- +goose StatementBegin
CREATE FUNCTION store_context_by_id(p_store_id uuid)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text, primary_host text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text,
         coalesce((SELECT d.hostname FROM domains_index d WHERE d.store_id = s.id AND d.is_primary), '')
    FROM stores s WHERE s.id = p_store_id;
$$;
CREATE FUNCTION store_context_by_host(p_hostname text)
RETURNS TABLE (id uuid, handle text, name text, status store_status, cell_id text,
               currency text, timezone text, primary_locale text, org_id uuid, is_development boolean, country text, primary_host text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT s.id, s.handle::text, s.name, s.status, s.cell_id, s.currency::text, s.timezone, s.primary_locale,
         s.org_id, s.is_development, s.country::text,
         coalesce((SELECT p.hostname FROM domains_index p WHERE p.store_id = s.id AND p.is_primary), '')
    FROM domains_index d JOIN stores s ON s.id = d.store_id WHERE d.hostname = p_hostname;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION store_context_by_id(uuid), store_context_by_host(text) TO sooquna_app, sooquna_platform;
ALTER TABLE stores DROP COLUMN handle_changed_at;
ALTER TABLE domains_index DROP COLUMN expires_at, DROP COLUMN redirect;
DROP TABLE domain_check_logs;
DROP TABLE domains;
