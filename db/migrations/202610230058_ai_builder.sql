-- AI Builder (sooquna-specs/suqoona-ai-builder-brief.txt): chat sessions,
-- jobs with their routing log, metering and feedback, the tool calls the
-- model made, and changesets (what a job changed, applied or undone).

-- +goose Up
CREATE TABLE ai_sessions (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  theme_id   uuid,                                  -- the theme the merchant picked (theme jobs)
  user_id    text NOT NULL,
  title      text NOT NULL DEFAULT '' CHECK (length(title) <= 200),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX ai_sessions_user_idx ON ai_sessions (store_id, user_id, updated_at DESC);

-- The conversation in API form (user/assistant turns with tool blocks), so a
-- session continues where it stopped. Purged after the retention period.
CREATE TABLE ai_messages (
  store_id   uuid NOT NULL,
  session_id uuid NOT NULL,
  seq        integer NOT NULL,
  job_id     uuid,
  role       text NOT NULL CHECK (role IN ('user', 'assistant')),
  content    jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, session_id, seq),
  FOREIGN KEY (store_id, session_id) REFERENCES ai_sessions (store_id, id) ON DELETE CASCADE
);

CREATE TABLE ai_jobs (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  session_id    uuid NOT NULL,
  request       text NOT NULL DEFAULT '',            -- cleared after the retention period
  task_type     text NOT NULL,
  complexity    text NOT NULL DEFAULT 'medium',
  items         integer NOT NULL DEFAULT 1,
  status        text NOT NULL DEFAULT 'running'
    CHECK (status IN ('queued', 'running', 'waiting', 'batch', 'finished', 'failed', 'cancelled', 'budget')),
  tier          text NOT NULL DEFAULT '',
  model         text NOT NULL DEFAULT '',
  summary       text NOT NULL DEFAULT '',
  error         text NOT NULL DEFAULT '',
  turns         integer NOT NULL DEFAULT 0,
  escalations   integer NOT NULL DEFAULT 0,
  validation_failures integer NOT NULL DEFAULT 0,
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens  bigint NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cost_usd      numeric(12,6) NOT NULL DEFAULT 0,
  credits       numeric(12,2) NOT NULL DEFAULT 0,
  batch_id      text,
  feedback      smallint CHECK (feedback IN (-1, 1)),
  feedback_comment text NOT NULL DEFAULT '' CHECK (length(feedback_comment) <= 2000),
  created_by    text NOT NULL DEFAULT '',
  created_at    timestamptz NOT NULL DEFAULT now(),
  finished_at   timestamptz,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, session_id) REFERENCES ai_sessions (store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_jobs_usage_idx ON ai_jobs (store_id, created_at);
CREATE INDEX ai_jobs_session_idx ON ai_jobs (store_id, session_id, created_at);
-- One running job per store (the concurrency limit), enforced by the database too.
CREATE UNIQUE INDEX ai_jobs_one_running_idx ON ai_jobs (store_id) WHERE status IN ('running', 'waiting');

-- Every model call: the routing decision and what it cost.
CREATE TABLE ai_calls (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  job_id        uuid NOT NULL,
  tier          text NOT NULL,
  model         text NOT NULL,
  reason        text NOT NULL DEFAULT '',
  outcome       text NOT NULL DEFAULT 'ok',          -- ok | refused | unavailable | error | budget
  batch         boolean NOT NULL DEFAULT false,
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cache_read_tokens  bigint NOT NULL DEFAULT 0,
  cache_write_tokens bigint NOT NULL DEFAULT 0,
  cost_usd      numeric(12,6) NOT NULL DEFAULT 0,
  latency_ms    integer NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, job_id) REFERENCES ai_jobs (store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_calls_created_idx ON ai_calls (created_at);

CREATE TABLE ai_tool_calls (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  job_id     uuid NOT NULL,
  name       text NOT NULL,
  input      jsonb NOT NULL DEFAULT '{}',
  result     jsonb NOT NULL DEFAULT '{}',
  is_error   boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, job_id) REFERENCES ai_jobs (store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_tool_calls_job_idx ON ai_tool_calls (store_id, job_id, created_at);

CREATE TABLE ai_changesets (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  job_id     uuid NOT NULL,
  session_id uuid NOT NULL,
  theme_id   uuid,
  status     text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'applied', 'discarded', 'undone')),
  applied_by text NOT NULL DEFAULT '',
  applied_at timestamptz,
  undone_at  timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, job_id) REFERENCES ai_jobs (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX ai_changesets_job_idx ON ai_changesets (store_id, job_id);

-- What a changeset changes. Theme items: a draft file (before = the draft
-- document before the job, after = after it) or a new section file.
-- Content items: one field of one object (before/after values), applied
-- only when accepted.
CREATE TABLE ai_changeset_items (
  store_id      uuid NOT NULL,
  id            uuid NOT NULL,
  changeset_id  uuid NOT NULL,
  position      integer NOT NULL,
  kind          text NOT NULL CHECK (kind IN ('theme_file', 'new_file', 'content')),
  path          text NOT NULL DEFAULT '',            -- theme items
  resource_type text NOT NULL DEFAULT '',            -- content: product | collection | page | article | media
  resource_id   text NOT NULL DEFAULT '',
  field         text NOT NULL DEFAULT '',            -- title, body_html, seo_title, seo_description, handle, alt
  locale        text NOT NULL DEFAULT '',            -- '' = the store's primary language; ar = translation
  label         text NOT NULL DEFAULT '',            -- what the merchant sees ("Linen abaya: description")
  before        jsonb,
  after         jsonb,
  base_version  integer,                             -- object version / draft version read
  saved         text,                                -- theme items: the saved file before Apply (Undo restores it)
  accepted      boolean NOT NULL DEFAULT true,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, changeset_id) REFERENCES ai_changesets (store_id, id) ON DELETE CASCADE
);
CREATE INDEX ai_changeset_items_cs_idx ON ai_changeset_items (store_id, changeset_id, position);
CREATE UNIQUE INDEX ai_changeset_items_target_idx ON ai_changeset_items (store_id, changeset_id, kind, path, resource_type, resource_id, field, locale);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['ai_sessions', 'ai_messages', 'ai_jobs', 'ai_calls', 'ai_tool_calls', 'ai_changesets', 'ai_changeset_items']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (store_id = NULLIF(current_setting(''app.store_id'', true), '''')::uuid) WITH CHECK (store_id = NULLIF(current_setting(''app.store_id'', true), '''')::uuid)', t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE ai_changeset_items, ai_changesets, ai_tool_calls, ai_calls, ai_jobs, ai_messages, ai_sessions;
