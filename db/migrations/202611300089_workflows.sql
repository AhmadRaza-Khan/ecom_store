-- Flow automation (specs-v2/55): workflows (a trigger, conditions, actions,
-- waits and loops) run on the store's events, on a schedule, or on selected
-- records. Edits make a new version; runs finish on the version they
-- started on. Every run keeps its step-by-step log for 30 days.

-- +goose Up
CREATE TABLE workflows (
  store_id           uuid NOT NULL REFERENCES stores (id),
  id                 uuid NOT NULL,
  name               text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  status             text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'paused')),
  current_version_id uuid,
  trigger_key        text NOT NULL DEFAULT '', -- of the current version (fast matching)
  template           text NOT NULL DEFAULT '',
  -- The staff member whose permissions the workflow acts with (re-checked
  -- on every run).
  activated_by       uuid,
  paused_reason      text,  -- loop | rate | access | staff
  next_run_at        timestamptz, -- scheduled workflows
  seen_until         timestamptz, -- abandoned checkouts already picked up
  created_by         uuid,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  version            integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX workflows_active_idx ON workflows (store_id, trigger_key) WHERE status = 'active';
CREATE INDEX workflows_due_idx ON workflows (next_run_at) WHERE status = 'active' AND next_run_at IS NOT NULL;
CREATE TRIGGER workflows_set_updated_at BEFORE UPDATE ON workflows FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE workflow_versions (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  workflow_id uuid NOT NULL,
  number      integer NOT NULL,
  definition  jsonb NOT NULL,
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, workflow_id, number),
  FOREIGN KEY (store_id, workflow_id) REFERENCES workflows (store_id, id) ON DELETE CASCADE
);

CREATE TABLE workflow_runs (
  store_id            uuid NOT NULL REFERENCES stores (id),
  id                  uuid NOT NULL,
  workflow_id         uuid NOT NULL,
  workflow_version_id uuid NOT NULL,
  event_id            uuid,  -- once per (version, event)
  trigger_key         text NOT NULL,
  resource_type       text NOT NULL DEFAULT '',
  resource_id         text NOT NULL DEFAULT '',
  depth               integer NOT NULL DEFAULT 0, -- workflows causing workflows (loop guard)
  test                boolean NOT NULL DEFAULT false, -- a test run: conditions only, no actions
  status              text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'waiting', 'succeeded', 'failed', 'cancelled')),
  cursor              jsonb NOT NULL DEFAULT '[]', -- where a waiting run resumes
  context             jsonb NOT NULL DEFAULT '{}',
  error               text,
  started_at          timestamptz NOT NULL DEFAULT now(),
  finished_at         timestamptz,
  wake_at             timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, workflow_id) REFERENCES workflows (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX workflow_runs_once_idx ON workflow_runs (store_id, workflow_version_id, event_id) WHERE event_id IS NOT NULL;
CREATE INDEX workflow_runs_list_idx ON workflow_runs (store_id, workflow_id, started_at DESC);
CREATE INDEX workflow_runs_wake_idx ON workflow_runs (wake_at) WHERE status = 'waiting';
CREATE INDEX workflow_runs_started_idx ON workflow_runs (started_at);

CREATE TABLE workflow_run_steps (
  store_id uuid NOT NULL REFERENCES stores (id),
  run_id   uuid NOT NULL,
  seq      integer NOT NULL,
  step_id  text NOT NULL,
  kind     text NOT NULL, -- condition | action | wait | foreach
  name     text NOT NULL DEFAULT '',
  status   text NOT NULL CHECK (status IN ('succeeded', 'failed', 'skipped', 'waiting')),
  input    jsonb NOT NULL DEFAULT '{}',
  output   jsonb NOT NULL DEFAULT '{}',
  error    text,
  at       timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, run_id, seq),
  FOREIGN KEY (store_id, run_id) REFERENCES workflow_runs (store_id, id) ON DELETE CASCADE
);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['workflows', 'workflow_versions', 'workflow_runs', 'workflow_run_steps']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Audit rows written by a workflow name it ("Workflow: Tag VIP orders").
ALTER TABLE audit_events DROP CONSTRAINT audit_events_actor_type_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_actor_type_check
  CHECK (actor_type IN ('user', 'api_client', 'customer', 'system', 'ops', 'workflow'));

-- Workflows and runs a month per plan (29).
UPDATE plans SET limits = limits || jsonb_build_object(
  'workflows', CASE coalesce(family, key) WHEN 'starter' THEN 5 WHEN 'basic' THEN 10 WHEN 'grow' THEN 50 WHEN 'advanced' THEN 200 ELSE 5 END,
  'workflow_runs', CASE coalesce(family, key) WHEN 'starter' THEN 1000 WHEN 'basic' THEN 5000 WHEN 'grow' THEN 50000 WHEN 'advanced' THEN 500000 ELSE 1000 END);

-- +goose Down
UPDATE plans SET limits = limits - 'workflows' - 'workflow_runs';
ALTER TABLE audit_events DROP CONSTRAINT audit_events_actor_type_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_actor_type_check
  CHECK (actor_type IN ('user', 'api_client', 'customer', 'system', 'ops'));
DROP TABLE workflow_run_steps;
DROP TABLE workflow_runs;
DROP TABLE workflow_versions;
DROP TABLE workflows;
