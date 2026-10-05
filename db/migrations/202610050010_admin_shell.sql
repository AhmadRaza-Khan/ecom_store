-- Admin shell (specs 07): saved views and the bulk-job framework.

-- +goose Up
CREATE TABLE saved_views (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  resource      text NOT NULL,          -- orders, products, customers, files, ...
  name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  filters       jsonb NOT NULL DEFAULT '{}',
  sort          text NOT NULL DEFAULT '',
  columns       text[] NOT NULL DEFAULT '{}',
  is_shared     boolean NOT NULL DEFAULT false,
  owner_user_id uuid NOT NULL,
  position      integer NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  version       integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX saved_views_resource_idx ON saved_views (store_id, resource, position);
CREATE TRIGGER saved_views_set_updated_at BEFORE UPDATE ON saved_views FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TYPE bulk_job_status AS ENUM ('queued', 'running', 'succeeded', 'failed', 'cancelled');
-- Merchant-visible job record (River holds the execution; this holds progress).
CREATE TABLE bulk_jobs (
  store_id    uuid NOT NULL,
  id          uuid NOT NULL,
  kind        text NOT NULL,
  status      bulk_job_status NOT NULL DEFAULT 'queued',
  progress    integer NOT NULL DEFAULT 0,
  total       integer NOT NULL DEFAULT 0,
  params      jsonb NOT NULL DEFAULT '{}',
  result      jsonb,
  error       text,
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX bulk_jobs_recent_idx ON bulk_jobs (store_id, created_at DESC);

ALTER TABLE saved_views ENABLE ROW LEVEL SECURITY;
ALTER TABLE saved_views FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON saved_views
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE bulk_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE bulk_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON bulk_jobs
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE bulk_jobs;
DROP TYPE bulk_job_status;
DROP TABLE saved_views;
