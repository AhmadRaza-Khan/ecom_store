-- Themes (specs 18 §2): Online Store 2.0-style packages stored as
-- content-addressed files. First-party ("library") themes are public code
-- shared by every store; installing one copies file pointers, so a store
-- only stores the files it changes.

-- +goose Up
-- Library themes, loaded from /themes/<key> by `migrate up` (like the
-- taxonomy). Old versions stay so updates can 3-way merge later.
CREATE TABLE library_blobs (
  sha  text PRIMARY KEY CHECK (sha ~ '^[0-9a-f]{64}$'),
  size integer NOT NULL,
  data bytea NOT NULL
);
CREATE TABLE library_themes (
  key        text NOT NULL CHECK (key ~ '^[a-z0-9-]{2,40}$'),
  version    text NOT NULL,
  name       text NOT NULL,
  manifest   jsonb NOT NULL DEFAULT '{}',   -- theme.json
  is_default boolean NOT NULL DEFAULT false, -- installed on new stores
  latest     boolean NOT NULL DEFAULT true,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (key, version)
);
CREATE UNIQUE INDEX library_themes_latest_idx ON library_themes (key) WHERE latest;
CREATE TABLE library_theme_files (
  key     text NOT NULL,
  version text NOT NULL,
  path    text NOT NULL,
  sha     text NOT NULL REFERENCES library_blobs (sha),
  size    integer NOT NULL,
  PRIMARY KEY (key, version, path),
  FOREIGN KEY (key, version) REFERENCES library_themes (key, version) ON DELETE CASCADE
);
GRANT SELECT ON library_blobs, library_themes, library_theme_files TO sooquna_app, sooquna_readonly;
REVOKE INSERT, UPDATE, DELETE ON library_blobs, library_themes, library_theme_files FROM sooquna_app;

CREATE TYPE theme_role AS ENUM ('main', 'unpublished', 'development');
CREATE TABLE themes (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  name            text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  role            theme_role NOT NULL DEFAULT 'unpublished',
  source          text NOT NULL CHECK (source IN ('library', 'upload', 'duplicate')),
  library_key     text,
  library_version text,
  version         integer NOT NULL DEFAULT 1,   -- bumps on every file change (render cache key)
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX themes_one_main_idx ON themes (store_id) WHERE role = 'main';
CREATE TRIGGER themes_set_updated_at BEFORE UPDATE ON themes FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A store's own file contents (edits, uploads). Library files are read from
-- library_blobs instead (theme_files.library).
CREATE TABLE theme_blobs (
  store_id   uuid NOT NULL REFERENCES stores (id),
  sha        text NOT NULL CHECK (sha ~ '^[0-9a-f]{64}$'),
  size       integer NOT NULL,
  data       bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, sha)
);

CREATE TABLE theme_files (
  store_id   uuid NOT NULL,
  theme_id   uuid NOT NULL,
  path       text NOT NULL,
  sha        text NOT NULL,
  size       integer NOT NULL,
  library    boolean NOT NULL DEFAULT false,
  updated_at timestamptz NOT NULL DEFAULT now(),
  updated_by text NOT NULL DEFAULT '',
  PRIMARY KEY (store_id, theme_id, path),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE
);

-- History for the code editor (19): one row per save; sha NULL = deleted.
CREATE TABLE theme_file_versions (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  theme_id   uuid NOT NULL,
  path       text NOT NULL,
  sha        text,
  library    boolean NOT NULL DEFAULT false,
  author     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE
);
CREATE INDEX theme_file_versions_path_idx ON theme_file_versions (store_id, theme_id, path, created_at DESC);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['themes', 'theme_blobs', 'theme_files', 'theme_file_versions']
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
DROP TABLE theme_file_versions;
DROP TABLE theme_files;
DROP TABLE theme_blobs;
DROP TABLE themes;
DROP TYPE theme_role;
DROP TABLE library_theme_files;
DROP TABLE library_themes;
DROP TABLE library_blobs;
