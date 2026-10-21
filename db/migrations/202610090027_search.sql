-- Search & filtering (specs 25): per-store synonyms, the storefront's
-- filters (Online Store > Search & discovery), and search terms for
-- popular-query suggestions and analytics (26). Documents themselves live
-- in Meilisearch.

-- +goose Up
CREATE TABLE search_synonyms (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  terms      text[] NOT NULL CHECK (cardinality(terms) BETWEEN 2 AND 20),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE TRIGGER search_synonyms_set_updated_at BEFORE UPDATE ON search_synonyms FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE search_filters (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('availability', 'price', 'product_type', 'vendor', 'tag', 'option', 'metafield', 'category')),
  key        text NOT NULL DEFAULT '',   -- option name ("Size") or metafield "namespace.key"
  label      text NOT NULL CHECK (length(label) BETWEEN 1 AND 100),
  position   integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, kind, key)
);

-- Whether the merchant has chosen filters (none chosen = Sooquna's defaults;
-- chosen and all removed = no filters).
CREATE TABLE search_settings (
  store_id           uuid PRIMARY KEY REFERENCES stores (id),
  filters_configured boolean NOT NULL DEFAULT false,
  updated_at         timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE search_terms (
  store_id uuid NOT NULL REFERENCES stores (id),
  day      date NOT NULL,
  term     text NOT NULL CHECK (length(term) BETWEEN 1 AND 200), -- normalized
  searches integer NOT NULL DEFAULT 0,
  results  integer NOT NULL DEFAULT 0,  -- of the last search
  clicks   integer NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, day, term)
);
CREATE INDEX search_terms_term_idx ON search_terms (store_id, term text_pattern_ops);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['search_synonyms', 'search_filters', 'search_settings', 'search_terms']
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
DROP TABLE search_terms;
DROP TABLE search_settings;
DROP TABLE search_filters;
DROP TABLE search_synonyms;
