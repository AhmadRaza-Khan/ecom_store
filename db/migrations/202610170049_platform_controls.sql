-- Platform controls that merchants see or that guard signup (specs 31):
-- the store's "allow support access" choice, feature flags, announcements,
-- maintenance mode, blocklists and trust flags. Managed by Sooquna staff;
-- the app roles only read what they need.

-- +goose Up
-- default: allowed while the store is on trial or a development store,
-- otherwise not; allowed / denied: the owner's explicit choice.
ALTER TABLE store_settings ADD COLUMN support_access text NOT NULL DEFAULT 'default'
  CHECK (support_access IN ('default', 'allowed', 'denied'));

-- Feature flags: on for everyone (enabled), or by rules
-- {"stores": [ids], "exclude": [ids], "plans": [keys], "countries": [codes], "percentage": 0-100}.
CREATE TABLE feature_flags (
  key         text PRIMARY KEY CHECK (key ~ '^[a-z][a-z0-9_.]{1,79}$'),
  description text NOT NULL DEFAULT '',
  enabled     boolean NOT NULL DEFAULT false,
  rules       jsonb NOT NULL DEFAULT '{}',
  updated_by  text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  version     integer NOT NULL DEFAULT 1
);
CREATE TRIGGER feature_flags_set_updated_at BEFORE UPDATE ON feature_flags FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Announcements in the merchant admin (banner and news feed), targeted by
-- {"plans": [keys], "countries": [codes], "statuses": [store statuses], "stores": [ids]}.
CREATE TABLE announcements (
  id          uuid PRIMARY KEY,
  title       text NOT NULL CHECK (length(title) BETWEEN 1 AND 200),
  body        text NOT NULL DEFAULT '' CHECK (length(body) <= 4000),
  link_url    text NOT NULL DEFAULT '' CHECK (link_url = '' OR link_url ~ '^https://'),
  link_label  text NOT NULL DEFAULT '',
  tone        text NOT NULL DEFAULT 'info' CHECK (tone IN ('info', 'success', 'warning', 'critical')),
  placement   text NOT NULL DEFAULT 'banner' CHECK (placement IN ('banner', 'feed')),
  audience    jsonb NOT NULL DEFAULT '{}',
  starts_at   timestamptz NOT NULL DEFAULT now(),
  ends_at     timestamptz,
  dismissible boolean NOT NULL DEFAULT true,
  created_by  text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  version     integer NOT NULL DEFAULT 1,
  CHECK (ends_at IS NULL OR ends_at > starts_at)
);
CREATE INDEX announcements_live_idx ON announcements (starts_at, ends_at);
CREATE TRIGGER announcements_set_updated_at BEFORE UPDATE ON announcements FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE announcement_dismissals (
  announcement_id uuid NOT NULL REFERENCES announcements (id) ON DELETE CASCADE,
  user_id         uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  dismissed_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (announcement_id, user_id)
);

-- Platform-wide switches ({"maintenance": {"admin": bool, "storefront": bool, "message": text}}).
CREATE TABLE platform_settings (
  key        text PRIMARY KEY,
  value      jsonb NOT NULL,
  updated_by text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now()
);

-- Blocklists checked at signup and store creation.
CREATE TABLE blocklist_entries (
  id         uuid PRIMARY KEY,
  kind       text NOT NULL CHECK (kind IN ('email', 'email_domain', 'phone', 'domain', 'ip')),
  value      citext NOT NULL CHECK (length(value) BETWEEN 1 AND 320),
  reason     text NOT NULL DEFAULT '',
  created_by text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (kind, value)
);

-- Trust & safety signals about a store (signup checks, chargebacks, reports,
-- keyword scans). Platform-owned: merchants never see them.
CREATE TABLE trust_flags (
  id          uuid PRIMARY KEY,
  store_id    uuid NOT NULL REFERENCES stores (id),
  source      text NOT NULL CHECK (source ~ '^[a-z_]{2,40}$'),
  score       integer NOT NULL DEFAULT 50 CHECK (score BETWEEN 0 AND 100),
  details     jsonb NOT NULL DEFAULT '{}',
  status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'reviewing', 'cleared', 'actioned')),
  reviewed_by text NOT NULL DEFAULT '',
  reviewed_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now()
);
-- One open flag per store and source: repeated signals raise its score.
CREATE UNIQUE INDEX trust_flags_open_idx ON trust_flags (store_id, source) WHERE status IN ('open', 'reviewing');
CREATE INDEX trust_flags_queue_idx ON trust_flags (status, score DESC, created_at);
CREATE TRIGGER trust_flags_set_updated_at BEFORE UPDATE ON trust_flags FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The app reads flags, announcements and settings; only Sooquna changes them.
REVOKE INSERT, UPDATE, DELETE ON feature_flags, announcements, platform_settings, blocklist_entries FROM sooquna_app;
REVOKE ALL ON trust_flags FROM sooquna_app, sooquna_readonly;

-- +goose Down
DROP TABLE trust_flags;
DROP TABLE blocklist_entries;
DROP TABLE platform_settings;
DROP TABLE announcement_dismissals;
DROP TABLE announcements;
DROP TABLE feature_flags;
ALTER TABLE store_settings DROP COLUMN support_access;
