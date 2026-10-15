-- Visual theme editor (specs 20 §4): one shared draft per theme holding the
-- JSON files the editor changed (templates, section groups, settings_data)
-- until Save writes them as new file versions.

-- +goose Up
CREATE TABLE theme_editor_drafts (
  store_id     uuid NOT NULL,
  theme_id     uuid NOT NULL,
  files        jsonb NOT NULL DEFAULT '{}',   -- {path: JSON document}
  base_version integer NOT NULL,              -- themes.version the draft started from
  version      integer NOT NULL DEFAULT 1,    -- bumps on every change (preview cache, conflict notice)
  updated_by   text NOT NULL DEFAULT '',
  updated_by_id text NOT NULL DEFAULT '',
  updated_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, theme_id),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE
);
ALTER TABLE theme_editor_drafts ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_editor_drafts FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_editor_drafts
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE theme_editor_drafts;
