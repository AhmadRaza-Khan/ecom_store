-- Two storefront fixes for Sahil, Sufra and Anbar, in every installed copy,
-- including files the merchant edited (the way 202610280060 did):
--   - the sticky add-to-cart bar on product pages stays hidden after a jump
--     back to the top (Sahil, Sufra; Anbar already had it): it only rechecked
--     when the main button crossed the screen edge, which a jump never does;
--   - slideshow slides keep their text and button in the middle at their
--     natural height (Sahil, Sufra, Anbar): the box stretched over the whole
--     slide and the button grew tall.
-- Each fix swaps an exact original line; the CSS fix keeps that line and adds
-- after it, so a file that already has the fix is skipped. An edited file
-- gets a history entry, so the merchant can take the change back. Running
-- it again changes nothing.

-- +goose Up
-- +goose StatementBegin
DO $$
DECLARE
  p    record;
  r    record;
  body bytea;
  new_sha text;
  lib  boolean;
BEGIN
  CREATE TEMP TABLE theme_fix_touched (store_id uuid, theme_id uuid) ON COMMIT DROP;

  FOR p IN SELECT * FROM (VALUES
    ($q$sahil$q$, $q$assets/theme.js$q$,
      $q$      new IntersectionObserver(([e]) => { this.hidden = e.isIntersecting || e.boundingClientRect.top > 0; }).observe(target);$q$,
      $q$      const update = (r = target.getBoundingClientRect()) => { this.hidden = r.bottom > 0 && r.top < innerHeight ? true : r.top > 0; };
      new IntersectionObserver(([e]) => update(e.boundingClientRect)).observe(target);
      // A jump (back to top) never crosses the button: check on scroll too.
      let queued = false;
      addEventListener('scroll', () => { if (!queued) { queued = true; requestAnimationFrame(() => { queued = false; update(); }); } }, { passive: true });$q$),
    ($q$sufra$q$, $q$assets/theme.js$q$,
      $q$      new IntersectionObserver(([e]) => { this.hidden = e.isIntersecting || e.boundingClientRect.top > 0; }).observe(target);$q$,
      $q$      const update = (r = target.getBoundingClientRect()) => { this.hidden = r.bottom > 0 && r.top < innerHeight ? true : r.top > 0; };
      new IntersectionObserver(([e]) => update(e.boundingClientRect)).observe(target);
      // A jump (back to top) never crosses the button: check on scroll too.
      let queued = false;
      addEventListener('scroll', () => { if (!queued) { queued = true; requestAnimationFrame(() => { queued = false; update(); }); } }, { passive: true });$q$),
    ($q$sahil$q$, $q$assets/base.css$q$,
      $q$.slideshow__dots button[aria-current="true"] { background: currentColor; }$q$,
      $q$.slideshow__dots button[aria-current="true"] { background: currentColor; }
/* Slides: the content sits in the middle of the slide at its natural height
   (a slide has no position class, so its box stretched over the slide and the
   button grew tall). */
.slideshow .banner__content { align-items: center; }
.banner__box { align-content: start; }$q$),
    ($q$anbar$q$, $q$assets/base.css$q$,
      $q$.slideshow__dots button[aria-current="true"] { background: currentColor; }$q$,
      $q$.slideshow__dots button[aria-current="true"] { background: currentColor; }
/* Slides: the content sits in the middle of the slide at its natural height
   (a slide has no position class, so its box stretched over the slide and the
   button grew tall). */
.slideshow .banner__content { align-items: center; }
.banner__box { align-content: start; }$q$),
    ($q$sufra$q$, $q$assets/base.css$q$,
      $q$.slideshow__dots button[aria-current="true"] { width: 1.6rem; background: currentColor; }$q$,
      $q$.slideshow__dots button[aria-current="true"] { width: 1.6rem; background: currentColor; }
/* Slides: the content sits in the middle of the slide at its natural height
   (a slide has no position class, so its box stretched over the slide and the
   button grew tall). */
.slideshow .banner__content { align-items: center; }
.banner__box { align-content: start; }$q$)
  ) AS v(key, path, old, new) LOOP

    -- The library's copies, every version.
    FOR r IN
      SELECT l.version, convert_from(b.data, 'UTF8') AS content
      FROM library_theme_files l JOIN library_blobs b ON b.sha = l.sha
      WHERE l.key = p.key AND l.path = p.path AND position(p.old IN convert_from(b.data, 'UTF8')) > 0
        AND position(p.new IN convert_from(b.data, 'UTF8')) = 0
    LOOP
      body := convert_to(replace(r.content, p.old, p.new), 'UTF8');
      new_sha := encode(sha256(body), 'hex');
      INSERT INTO library_blobs (sha, size, data) VALUES (new_sha, length(body), body) ON CONFLICT DO NOTHING;
      UPDATE library_theme_files SET sha = new_sha, size = length(body)
      WHERE key = p.key AND version = r.version AND path = p.path;
    END LOOP;

    -- Installed copies, edited or not.
    FOR r IN
      SELECT f.store_id, f.theme_id, f.sha AS old_sha, f.library, convert_from(coalesce(tb.data, lb.data), 'UTF8') AS content
      FROM theme_files f
      JOIN themes t ON t.store_id = f.store_id AND t.id = f.theme_id
      LEFT JOIN theme_blobs tb ON NOT f.library AND tb.store_id = f.store_id AND tb.sha = f.sha
      LEFT JOIN library_blobs lb ON f.library AND lb.sha = f.sha
      WHERE t.library_key = p.key AND f.path = p.path
        AND position(p.old IN convert_from(coalesce(tb.data, lb.data), 'UTF8')) > 0
        AND position(p.new IN convert_from(coalesce(tb.data, lb.data), 'UTF8')) = 0
    LOOP
      body := convert_to(replace(r.content, p.old, p.new), 'UTF8');
      new_sha := encode(sha256(body), 'hex');
      -- Unchanged from the library now: point at the shared blob.
      lib := EXISTS (SELECT 1 FROM library_blobs WHERE library_blobs.sha = new_sha);
      IF NOT lib THEN
        INSERT INTO theme_blobs (store_id, sha, size, data) VALUES (r.store_id, new_sha, length(body), body) ON CONFLICT DO NOTHING;
      END IF;
      IF NOT r.library THEN
        -- The merchant's file: what it was (if its history lacks it), then the fix.
        INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, library, author)
        SELECT r.store_id, gen_random_uuid(), r.theme_id, p.path, r.old_sha, false, 'Sooquna'
        WHERE NOT EXISTS (SELECT 1 FROM theme_file_versions v
          WHERE v.store_id = r.store_id AND v.theme_id = r.theme_id AND v.path = p.path AND v.sha = r.old_sha);
        INSERT INTO theme_file_versions (store_id, id, theme_id, path, sha, library, author, created_at)
        VALUES (r.store_id, gen_random_uuid(), r.theme_id, p.path, new_sha, lib, 'Sooquna', clock_timestamp());
      END IF;
      UPDATE theme_files SET sha = new_sha, size = length(body), library = lib, updated_at = now()
      WHERE store_id = r.store_id AND theme_id = r.theme_id AND path = p.path;
      INSERT INTO theme_fix_touched VALUES (r.store_id, r.theme_id);
    END LOOP;
  END LOOP;

  -- A new version number makes renderers reload the theme.
  UPDATE themes t SET version = t.version + 1, updated_at = now()
  FROM (SELECT DISTINCT store_id, theme_id FROM theme_fix_touched) x
  WHERE t.store_id = x.store_id AND t.id = x.theme_id;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Data fix: nothing to undo (edited files can be taken back from their history).
SELECT 1;
