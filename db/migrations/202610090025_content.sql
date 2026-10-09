-- Online store content (specs 21): pages, blogs and articles, comments,
-- menus, URL redirects, policies, preferences and form submissions.

-- +goose Up
CREATE TABLE pages (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  title            text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  handle           text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  body_html        text NOT NULL DEFAULT '',     -- sanitized on write
  template_suffix  text NOT NULL DEFAULT '',
  custom_page_name text NOT NULL DEFAULT '',     -- renders custom_pages/<name> (18 §6)
  published_at     timestamptz,                  -- NULL = hidden
  publish_at       timestamptz,                  -- scheduled
  seo_title        text NOT NULL DEFAULT '',
  seo_description  text NOT NULL DEFAULT '',
  author           text NOT NULL DEFAULT '',
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  deleted_at       timestamptz,
  version          integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX pages_handle_idx ON pages (store_id, handle) WHERE deleted_at IS NULL;
CREATE INDEX pages_publish_at_idx ON pages (publish_at) WHERE publish_at IS NOT NULL AND published_at IS NULL;
CREATE TRIGGER pages_set_updated_at BEFORE UPDATE ON pages FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE blogs (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  title           text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  handle          text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  comments        text NOT NULL DEFAULT 'disabled' CHECK (comments IN ('disabled', 'moderated', 'auto_published')),
  template_suffix text NOT NULL DEFAULT '',
  seo_title       text NOT NULL DEFAULT '',
  seo_description text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, handle)
);
CREATE TRIGGER blogs_set_updated_at BEFORE UPDATE ON blogs FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE articles (
  store_id        uuid NOT NULL,
  id              uuid NOT NULL,
  blog_id         uuid NOT NULL,
  title           text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  handle          text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 255),
  author          text NOT NULL DEFAULT '',
  body_html       text NOT NULL DEFAULT '',
  summary_html    text NOT NULL DEFAULT '',
  image_asset_id  uuid,
  image_alt       text NOT NULL DEFAULT '',
  tags            text[] NOT NULL DEFAULT '{}',
  template_suffix text NOT NULL DEFAULT '',
  published_at    timestamptz,
  publish_at      timestamptz,
  seo_title       text NOT NULL DEFAULT '',
  seo_description text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  version         integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, blog_id, handle),
  FOREIGN KEY (store_id, blog_id) REFERENCES blogs (store_id, id) ON DELETE CASCADE
);
CREATE INDEX articles_blog_idx ON articles (store_id, blog_id, published_at DESC NULLS LAST, id);
CREATE INDEX articles_publish_at_idx ON articles (publish_at) WHERE publish_at IS NOT NULL AND published_at IS NULL;
CREATE INDEX articles_tags_idx ON articles USING gin (tags);
CREATE TRIGGER articles_set_updated_at BEFORE UPDATE ON articles FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE comments (
  store_id   uuid NOT NULL,
  id         uuid NOT NULL,
  article_id uuid NOT NULL,
  author     text NOT NULL CHECK (length(author) BETWEEN 1 AND 100),
  email      text NOT NULL,
  body       text NOT NULL CHECK (length(body) BETWEEN 1 AND 5000),
  status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'published', 'spam', 'removed')),
  spam_score integer NOT NULL DEFAULT 0,
  ip         inet,
  user_agent text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, article_id) REFERENCES articles (store_id, id) ON DELETE CASCADE
);
CREATE INDEX comments_article_idx ON comments (store_id, article_id, created_at);
CREATE INDEX comments_status_idx ON comments (store_id, status, created_at DESC);

-- Navigation: items are a tree (3 levels) of typed links; references by id
-- keep working when handles change.
CREATE TABLE menus (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  handle     text NOT NULL CHECK (handle ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(handle) <= 100),
  title      text NOT NULL CHECK (length(title) BETWEEN 1 AND 255),
  items      jsonb NOT NULL DEFAULT '[]',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, handle)
);
CREATE TRIGGER menus_set_updated_at BEFORE UPDATE ON menus FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE redirects (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  path       text NOT NULL CHECK (path ~ '^/' AND length(path) <= 1024),
  target     text NOT NULL CHECK (length(target) BETWEEN 1 AND 2048),
  kind       smallint NOT NULL DEFAULT 301 CHECK (kind IN (301, 302)),
  force      boolean NOT NULL DEFAULT false,  -- redirect even if the page exists
  automatic  boolean NOT NULL DEFAULT false,  -- created by a handle change
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX redirects_path_idx ON redirects (store_id, lower(path));
CREATE TRIGGER redirects_set_updated_at BEFORE UPDATE ON redirects FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE policies (
  store_id   uuid NOT NULL REFERENCES stores (id),
  kind       text NOT NULL CHECK (kind IN ('refund', 'privacy', 'terms', 'shipping', 'contact', 'legal')),
  title      text NOT NULL,
  body_html  text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, kind)
);
CREATE TRIGGER policies_set_updated_at BEFORE UPDATE ON policies FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Online store > Preferences. The password itself stays on store_settings
-- (launch removes it, 06).
CREATE TABLE online_store_prefs (
  store_id             uuid PRIMARY KEY REFERENCES stores (id),
  home_title           text NOT NULL DEFAULT '',
  home_description     text NOT NULL DEFAULT '',
  share_image_asset_id uuid,
  password_message     text NOT NULL DEFAULT '',
  spam_protection      boolean NOT NULL DEFAULT true,
  blocked_countries    text[] NOT NULL DEFAULT '{}',
  updated_at           timestamptz NOT NULL DEFAULT now(),
  version              integer NOT NULL DEFAULT 1
);
CREATE TRIGGER online_store_prefs_set_updated_at BEFORE UPDATE ON online_store_prefs FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE contact_submissions (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  form_type  text NOT NULL DEFAULT 'contact',
  name       text NOT NULL DEFAULT '',
  email      text NOT NULL DEFAULT '',
  phone      text NOT NULL DEFAULT '',
  body       text NOT NULL DEFAULT '',
  fields     jsonb NOT NULL DEFAULT '{}',     -- extra contact[...] fields
  page_url   text NOT NULL DEFAULT '',
  spam_score integer NOT NULL DEFAULT 0,
  ip         inet,
  created_at timestamptz NOT NULL DEFAULT now(),
  read_at    timestamptz,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX contact_submissions_list_idx ON contact_submissions (store_id, created_at DESC, id);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['pages', 'blogs', 'articles', 'comments', 'menus', 'redirects', 'policies', 'online_store_prefs', 'contact_submissions']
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
DROP TABLE contact_submissions;
DROP TABLE online_store_prefs;
DROP TABLE policies;
DROP TABLE redirects;
DROP TABLE menus;
DROP TABLE comments;
DROP TABLE articles;
DROP TABLE blogs;
DROP TABLE pages;
