-- AI features (specs-v2/54): one-shot drafts ("Generate" next to a field),
-- the store's brand voice, the admin assistant and image tools. Nothing the
-- AI produces is written without the merchant accepting it.

-- +goose Up
-- Every one-shot AI request: what it was for and what it cost. The prompt
-- and answer (contact details scrubbed) are kept 7 days for debugging, then
-- cleared; the usage row stays for credits and abuse monitoring.
CREATE TABLE ai_requests (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  user_id       uuid,
  feature       text NOT NULL,
  model         text NOT NULL DEFAULT '',
  input_tokens  bigint NOT NULL DEFAULT 0,
  output_tokens bigint NOT NULL DEFAULT 0,
  cost_usd      numeric(12,6) NOT NULL DEFAULT 0,
  credits       numeric(12,2) NOT NULL DEFAULT 0,
  status        text NOT NULL CHECK (status IN ('ok', 'failed', 'refused')),
  error         text NOT NULL DEFAULT '',
  debug         jsonb,
  created_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX ai_requests_usage_idx ON ai_requests (store_id, created_at);
CREATE INDEX ai_requests_debug_idx ON ai_requests (created_at) WHERE debug IS NOT NULL;

-- The store's brand voice and AI preferences.
CREATE TABLE ai_brand_profiles (
  store_id     uuid PRIMARY KEY REFERENCES stores (id),
  tone         text NOT NULL DEFAULT 'friendly'
    CHECK (tone IN ('friendly', 'professional', 'luxury', 'playful', 'minimal', 'persuasive')),
  about        text NOT NULL DEFAULT '' CHECK (length(about) <= 1000), -- who the store sells to, what it stands for
  glossary     jsonb NOT NULL DEFAULT '[]',   -- [{term, ar, note}]: names kept as they are, fixed translations
  banned_words text[] NOT NULL DEFAULT '{}',
  arabic       text NOT NULL DEFAULT 'native' CHECK (arabic IN ('native', 'translate')), -- write Arabic directly, or translate
  dialect      text NOT NULL DEFAULT 'msa' CHECK (dialect IN ('msa', 'gulf')),
  translation  text NOT NULL DEFAULT 'auto' CHECK (translation IN ('auto', 'ai', 'mt')), -- automatic translation provider
  smart_search boolean NOT NULL DEFAULT false, -- meaning-based storefront search (when the platform has an embedder)
  version      integer NOT NULL DEFAULT 1,
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER ai_brand_profiles_set_updated_at BEFORE UPDATE ON ai_brand_profiles FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The admin assistant: one person's conversations, kept 30 days.
CREATE TABLE assistant_conversations (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  user_id    uuid NOT NULL,
  title      text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX assistant_conversations_user_idx ON assistant_conversations (store_id, user_id, updated_at DESC);
CREATE INDEX assistant_conversations_age_idx ON assistant_conversations (updated_at);
CREATE TRIGGER assistant_conversations_set_updated_at BEFORE UPDATE ON assistant_conversations FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE assistant_messages (
  store_id        uuid NOT NULL REFERENCES stores (id),
  conversation_id uuid NOT NULL,
  seq             integer NOT NULL,
  role            text NOT NULL CHECK (role IN ('user', 'assistant')),
  content         jsonb NOT NULL,              -- the model message (text, tool calls and results)
  display         jsonb NOT NULL DEFAULT '{}', -- what the panel shows: text, sources, proposed actions
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, conversation_id, seq),
  FOREIGN KEY (store_id, conversation_id) REFERENCES assistant_conversations (store_id, id) ON DELETE CASCADE
);

-- Image tools: background removal and replacement, enlarging. The result
-- is a new file in the store's library; the original is kept.
CREATE TABLE ai_image_edits (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  source_asset_id uuid NOT NULL,
  operation       text NOT NULL CHECK (operation IN ('remove_background', 'replace_background', 'enlarge')),
  preset          text NOT NULL DEFAULT '',
  status          text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed')),
  result_asset_id uuid,
  error           text NOT NULL DEFAULT '',
  created_by      uuid,
  created_at      timestamptz NOT NULL DEFAULT now(),
  finished_at     timestamptz,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX ai_image_edits_source_idx ON ai_image_edits (store_id, source_asset_id, created_at DESC);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['ai_requests', 'ai_brand_profiles', 'assistant_conversations', 'assistant_messages', 'ai_image_edits']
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
DROP TABLE ai_image_edits;
DROP TABLE assistant_messages;
DROP TABLE assistant_conversations;
DROP TABLE ai_brand_profiles;
DROP TABLE ai_requests;
