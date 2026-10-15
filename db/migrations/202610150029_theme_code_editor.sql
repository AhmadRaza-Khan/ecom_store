-- Theme code editor (specs 19): whole-theme restore points, and the
-- theme-check problems a draft theme was saved with.

-- +goose Up
-- A restore point is the theme's file list at one moment (blobs are
-- content-addressed and never deleted, so pointers are enough).
CREATE TABLE theme_snapshots (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  theme_id   uuid NOT NULL,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  automatic  boolean NOT NULL DEFAULT false,
  theme_version integer NOT NULL,   -- themes.version when taken (daily job skips unchanged themes)
  files      jsonb NOT NULL,        -- [{path, sha, size, library}]
  author     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE
);
CREATE INDEX theme_snapshots_theme_idx ON theme_snapshots (store_id, theme_id, created_at DESC);
ALTER TABLE theme_snapshots ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_snapshots FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_snapshots
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Drafts accept files with errors (the live theme doesn't); the editor
-- flags them until they're fixed.
ALTER TABLE theme_files ADD COLUMN problems jsonb NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE theme_files DROP COLUMN problems;
DROP TABLE theme_snapshots;
