-- Sahil's hero: the picture (or the placeholder) set the banner's height,
-- so a tall or portrait image made the hero far taller than the screen and
-- pushed its heading out of view. themes/sahil (1.1.0) now fills the banner
-- instead, and `migrate up` syncs that to stores on 1.1.0. This brings the
-- same CSS change to Sahil 1.0.0: the library copy and every installed 1.0.0
-- copy whose base.css the merchant never edited. Edited stylesheets stay the
-- merchant's.

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE
  old_sha text;
  css     text;
  body    bytea;
  new_sha text;
BEGIN
  SELECT l.sha, convert_from(b.data, 'UTF8') INTO old_sha, css
  FROM library_theme_files l JOIN library_blobs b ON b.sha = l.sha
  WHERE l.key = 'sahil' AND l.version = '1.0.0' AND l.path = 'assets/base.css';
  IF old_sha IS NULL OR position('.banner__media { position: relative; }' IN css) = 0 THEN
    RETURN; -- no Sahil 1.0.0 here, or already fixed
  END IF;

  css := replace(css, '.banner__media { position: relative; }',
    E'/* The picture fills the banner; the height setting sizes it (a tall or\n   portrait image, or the placeholder, never stretches the hero). */\n.banner__media { position: absolute; inset: 0; overflow: hidden; }');
  css := replace(css, '.banner__content { position: relative; z-index: 1; display: flex; padding-block: 2.5rem; }',
    '.banner__content { position: relative; z-index: 1; display: flex; padding-block: 2.5rem; min-height: inherit; }');
  body := convert_to(css, 'UTF8');
  new_sha := encode(sha256(body), 'hex');

  INSERT INTO library_blobs (sha, size, data) VALUES (new_sha, length(body), body) ON CONFLICT DO NOTHING;
  UPDATE library_theme_files SET sha = new_sha, size = length(body)
  WHERE key = 'sahil' AND version = '1.0.0' AND path = 'assets/base.css';

  WITH fixed AS (
    UPDATE theme_files f SET sha = new_sha, size = length(body), updated_at = now()
    FROM themes t
    WHERE t.store_id = f.store_id AND t.id = f.theme_id
      AND t.library_key = 'sahil' AND t.library_version = '1.0.0'
      AND f.path = 'assets/base.css' AND f.library AND f.sha = old_sha
    RETURNING f.store_id, f.theme_id
  )
  -- A new version number makes renderers reload the theme.
  UPDATE themes t SET version = t.version + 1, updated_at = now()
  FROM fixed WHERE t.store_id = fixed.store_id AND t.id = fixed.theme_id;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Data fix: nothing to undo.
SELECT 1;
