-- Themes kept in sync with a GitHub branch (specs-v2/47 §2): the Sooquna
-- GitHub App's installations a store may use, the theme ↔ branch
-- connections, and each connection's agreed version of every file.

-- +goose Up
ALTER TABLE themes DROP CONSTRAINT themes_source_check;
ALTER TABLE themes ADD CONSTRAINT themes_source_check CHECK (source IN ('library', 'upload', 'duplicate', 'github'));

-- Installations of the GitHub App this store's staff linked (after GitHub
-- showed the installation is theirs). No secrets: tokens are minted per use.
CREATE TABLE github_installations (
  store_id        uuid NOT NULL REFERENCES stores (id),
  installation_id bigint NOT NULL,
  account_login   text NOT NULL,
  account_type    text NOT NULL DEFAULT 'User', -- User | Organization
  suspended       boolean NOT NULL DEFAULT false,
  created_by      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, installation_id)
);
CREATE INDEX github_installations_installation_idx ON github_installations (installation_id);

CREATE TABLE theme_git_connections (
  store_id           uuid NOT NULL,
  id                 uuid NOT NULL,
  theme_id           uuid NOT NULL,
  installation_id    bigint NOT NULL,
  repo               text NOT NULL CHECK (repo ~ '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'), -- owner/name
  branch             text NOT NULL CHECK (length(branch) BETWEEN 1 AND 250),
  path               text NOT NULL DEFAULT '' CHECK (path !~ '(^/|/$|\.\.)'),       -- folder in a monorepo
  status             text NOT NULL DEFAULT 'connected' CHECK (status IN ('connected', 'error', 'disconnected')),
  last_error         text NOT NULL DEFAULT '',
  failed_files       jsonb NOT NULL DEFAULT '[]', -- [{path, message}] the theme refused
  last_synced_sha    text NOT NULL DEFAULT '',    -- the branch commit last agreed on
  last_synced_at     timestamptz,
  theme_version      integer NOT NULL DEFAULT 0,  -- themes.version at that point
  conflict_pr_url    text NOT NULL DEFAULT '',    -- the latest pull request with admin changes that conflicted
  created_by         text NOT NULL DEFAULT '',
  created_at         timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, installation_id) REFERENCES github_installations (store_id, installation_id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX theme_git_connections_theme_idx ON theme_git_connections (store_id, theme_id);
CREATE UNIQUE INDEX theme_git_connections_branch_idx ON theme_git_connections (store_id, repo, branch, path);
CREATE INDEX theme_git_connections_repo_idx ON theme_git_connections (installation_id, repo, branch);

-- The version of each file both sides last agreed on: its git blob sha and
-- its theme sha (sha256). Whichever side differs from it changed.
CREATE TABLE theme_git_files (
  store_id      uuid NOT NULL,
  connection_id uuid NOT NULL,
  path          text NOT NULL,
  git_sha       text NOT NULL,
  theme_sha     text NOT NULL,
  PRIMARY KEY (store_id, connection_id, path),
  FOREIGN KEY (store_id, connection_id) REFERENCES theme_git_connections (store_id, id) ON DELETE CASCADE
);

ALTER TABLE github_installations ENABLE ROW LEVEL SECURITY;
ALTER TABLE github_installations FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON github_installations
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE theme_git_connections ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_git_connections FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_git_connections
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE theme_git_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_git_files FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_git_files
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE theme_git_files;
DROP TABLE theme_git_connections;
DROP TABLE github_installations;
UPDATE themes SET source = 'upload' WHERE source = 'github';
ALTER TABLE themes DROP CONSTRAINT themes_source_check;
ALTER TABLE themes ADD CONSTRAINT themes_source_check CHECK (source IN ('library', 'upload', 'duplicate'));
