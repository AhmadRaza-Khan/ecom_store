-- "Was this page helpful?" on sooquna.com/docs (specs 33 §1): counts per
-- page and language, nothing about who voted.

-- +goose Up
CREATE TABLE docs_feedback (
  path        text NOT NULL CHECK (path ~ '^/(ar/)?docs(/[a-z0-9._-]+)*$' AND length(path) <= 200),
  locale      text NOT NULL CHECK (locale IN ('en', 'ar')),
  helpful     bigint NOT NULL DEFAULT 0,
  not_helpful bigint NOT NULL DEFAULT 0,
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (path, locale)
);
REVOKE ALL ON docs_feedback FROM sooquna_app;

-- +goose Down
DROP TABLE docs_feedback;
