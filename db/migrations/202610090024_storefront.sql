-- Storefront rendering (specs 17): the store context carries its primary
-- host, so other hosts (old handles, www, custom domains) can 301 to it.

-- +goose Up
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

-- +goose Down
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
