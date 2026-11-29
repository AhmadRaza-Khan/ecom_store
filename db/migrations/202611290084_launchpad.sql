-- Scheduled publishing and the launchpad (specs-v2/57): big sale events
-- (White Friday, Ramadan, Eid, National Day) run on their own. At the
-- start, one job applies every change in one transaction (theme, prices,
-- visibility, discounts, menus, the password page). Each change keeps a
-- snapshot of what it replaced, and the end puts it back. A theme can also
-- be scheduled to go live, optionally switching back later. Products,
-- pages and articles get unpublish_at next to their publish_at.

-- +goose Up
CREATE TABLE launch_events (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 255),
  starts_at    timestamptz NOT NULL,
  ends_at      timestamptz,  -- NULL: the changes stay (an opening, a permanent switch)
  status       text NOT NULL DEFAULT 'draft'
    CHECK (status IN ('draft', 'scheduled', 'running', 'live', 'reverting', 'completed', 'failed', 'cancelled')),
  failed_phase text CHECK (failed_phase IN ('start', 'end')),
  error        text,
  started_at   timestamptz,
  ended_at     timestamptz,
  preflight    jsonb NOT NULL DEFAULT '{}',  -- the last check's warnings and errors
  created_by   text NOT NULL DEFAULT '',
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  version      integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  CHECK (ends_at IS NULL OR ends_at > starts_at)
);
CREATE INDEX launch_events_list_idx ON launch_events (store_id, starts_at DESC, id);
CREATE INDEX launch_events_due_start_idx ON launch_events (starts_at) WHERE status = 'scheduled';
CREATE INDEX launch_events_due_end_idx ON launch_events (ends_at) WHERE status = 'live';
CREATE TRIGGER launch_events_set_updated_at BEFORE UPDATE ON launch_events FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE launch_event_actions (
  store_id     uuid NOT NULL,
  id           uuid NOT NULL,
  event_id     uuid NOT NULL,
  position     integer NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('theme_publish', 'theme_file', 'products_publish', 'collections_publish', 'prices',
    'discounts', 'menu', 'password')),
  params       jsonb NOT NULL DEFAULT '{}',
  snapshot     jsonb,  -- what the start replaced; the end restores it
  start_status text NOT NULL DEFAULT 'pending' CHECK (start_status IN ('pending', 'done', 'skipped', 'failed')),
  end_status   text NOT NULL DEFAULT 'pending' CHECK (end_status IN ('pending', 'done', 'skipped', 'failed')),
  error        text,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, event_id, position),
  FOREIGN KEY (store_id, event_id) REFERENCES launch_events (store_id, id) ON DELETE CASCADE
);

CREATE TABLE theme_publish_schedules (
  store_id          uuid NOT NULL,
  id                uuid NOT NULL,
  theme_id          uuid NOT NULL,
  publish_at        timestamptz NOT NULL,
  revert_at         timestamptz,
  previous_theme_id uuid,  -- set when it went live: the one switched back to
  status            text NOT NULL DEFAULT 'scheduled'
    CHECK (status IN ('scheduled', 'published', 'reverted', 'cancelled', 'failed')),
  error             text,
  created_by        text NOT NULL DEFAULT '',
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  CHECK (revert_at IS NULL OR revert_at > publish_at),
  FOREIGN KEY (store_id, theme_id) REFERENCES themes (store_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX theme_publish_schedules_open_idx ON theme_publish_schedules (store_id, theme_id) WHERE status IN ('scheduled', 'published');
CREATE INDEX theme_publish_schedules_due_idx ON theme_publish_schedules (publish_at) WHERE status = 'scheduled';
CREATE INDEX theme_publish_schedules_revert_idx ON theme_publish_schedules (revert_at) WHERE status = 'published' AND revert_at IS NOT NULL;

-- Scheduled hiding, next to scheduled publishing.
ALTER TABLE products ADD COLUMN unpublish_at timestamptz;
ALTER TABLE pages ADD COLUMN unpublish_at timestamptz;
ALTER TABLE articles ADD COLUMN unpublish_at timestamptz;
CREATE INDEX products_unpublish_at_idx ON products (unpublish_at) WHERE unpublish_at IS NOT NULL AND deleted_at IS NULL;
CREATE INDEX pages_unpublish_at_idx ON pages (unpublish_at) WHERE unpublish_at IS NOT NULL;
CREATE INDEX articles_unpublish_at_idx ON articles (unpublish_at) WHERE unpublish_at IS NOT NULL;

ALTER TABLE launch_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE launch_events FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON launch_events
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE launch_event_actions ENABLE ROW LEVEL SECURITY;
ALTER TABLE launch_event_actions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON launch_event_actions
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE theme_publish_schedules ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_publish_schedules FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_publish_schedules
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- launchpad.manage goes to the roles that can publish themes.
UPDATE roles SET permissions = array_append(permissions, 'launchpad.manage')
  WHERE 'online_store.themes.publish' = ANY (permissions) AND NOT 'launchpad.manage' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'launchpad.manage');
DROP INDEX articles_unpublish_at_idx;
DROP INDEX pages_unpublish_at_idx;
DROP INDEX products_unpublish_at_idx;
ALTER TABLE articles DROP COLUMN unpublish_at;
ALTER TABLE pages DROP COLUMN unpublish_at;
ALTER TABLE products DROP COLUMN unpublish_at;
DROP TABLE theme_publish_schedules;
DROP TABLE launch_event_actions;
DROP TABLE launch_events;
