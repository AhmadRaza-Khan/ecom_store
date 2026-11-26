-- Merchant help center (specs-v2/59): "Was this page helpful?" also counts
-- votes on sooquna.com/help, and help searches that found nothing are counted
-- (the content backlog). Like docs_feedback: totals only, no searcher.

-- +goose Up
ALTER TABLE docs_feedback DROP CONSTRAINT docs_feedback_path_check;
ALTER TABLE docs_feedback ADD CONSTRAINT docs_feedback_path_check
  CHECK (path ~ '^/(ar/)?(docs|help)(/[a-z0-9._-]+)*$' AND length(path) <= 200);

CREATE TABLE help_searches (
  query       text NOT NULL CHECK (length(query) BETWEEN 2 AND 100),
  locale      text NOT NULL CHECK (locale IN ('en', 'ar')),
  searches    bigint NOT NULL DEFAULT 0, -- times searched with no result
  first_seen  timestamptz NOT NULL DEFAULT now(),
  last_seen   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (query, locale)
);
REVOKE ALL ON help_searches FROM sooquna_app;

-- +goose Down
DROP TABLE help_searches;
DELETE FROM docs_feedback WHERE path ~ '^/(ar/)?help';
ALTER TABLE docs_feedback DROP CONSTRAINT docs_feedback_path_check;
ALTER TABLE docs_feedback ADD CONSTRAINT docs_feedback_path_check
  CHECK (path ~ '^/(ar/)?docs(/[a-z0-9._-]+)*$' AND length(path) <= 200);
