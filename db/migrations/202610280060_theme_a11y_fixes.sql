-- Accessibility fixes (specs 37: WCAG 2.1 AA) for Sahil and Sufra, in every
-- installed copy, including files the merchant edited, without a new theme
-- version:
--   - muted text dark enough to read (Sahil's colour schemes: 62% -> 68%);
--   - testimonial stars announced as an image;
--   - the cart icon named by its text, with the item count;
--   - the product-card and cart-line picture links (the title link next to
--     them goes to the same place) left out of the tab order and the
--     accessibility tree.
-- It also brings Sahil's hero fix (migration 202610240059) to stylesheets the
-- merchant edited, which that migration left alone.
--
-- Each fix swaps exact original lines for the fixed ones, so the rest of an
-- edited file stays the merchant's, and a line the merchant rewrote is left
-- as they wrote it. An edited file gets a history entry ("Older versions"),
-- so the merchant can take the change back. Running it again changes
-- nothing: a fixed file no longer contains the original lines.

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
  CREATE TEMP TABLE theme_a11y_touched (store_id uuid, theme_id uuid) ON COMMIT DROP;

  FOR p IN SELECT * FROM (VALUES
    ('sahil', 'snippets/css-variables.liquid',
      '--muted: color-mix(in srgb, var(--fg) 62%, var(--bg));',
      '--muted: color-mix(in srgb, var(--fg) 68%, var(--bg));'),
    ('sahil', 'blocks/testimonial.liquid', '<div class="stars" aria-label=', '<div class="stars" role="img" aria-label='),
    ('sufra', 'blocks/testimonial.liquid', '<div class="stars" aria-label=', '<div class="stars" role="img" aria-label='),
    ('sahil', 'snippets/cart-items.liquid', '<a href="{{ item.url }}" class="cart-item__media">',
      '<a href="{{ item.url }}" class="cart-item__media" tabindex="-1" aria-hidden="true">'),
    ('sufra', 'snippets/cart-items.liquid', '<a href="{{ item.url }}" class="cart-item__media">',
      '<a href="{{ item.url }}" class="cart-item__media" tabindex="-1" aria-hidden="true">'),
    ('sahil', 'sections/header.liquid', E'data-cart-toggle aria-label="{{ \'sections.cart.title\' | t }}">',
      E'data-cart-toggle>\n        <span class="visually-hidden">{{ \'sections.cart.title\' | t }}</span>'),
    ('sufra', 'sections/header.liquid', E'data-cart-toggle aria-label="{{ \'sections.cart.title\' | t }}">',
      E'data-cart-toggle>\n        <span class="visually-hidden">{{ \'sections.cart.title\' | t }}</span>'),
    ('sahil', 'snippets/product-card.liquid', '<a href="{{ product.url }}" class="card__media" aria-label="{{ product.title }}">',
      '<a href="{{ product.url }}" class="card__media" tabindex="-1" aria-hidden="true">'),
    ('sufra', 'snippets/product-card.liquid', '<a href="{{ product.url }}" class="card__media" tabindex="-1">',
      '<a href="{{ product.url }}" class="card__media" tabindex="-1" aria-hidden="true">'),
    ('sahil', 'assets/base.css', '.banner__media { position: relative; }',
      E'/* The picture fills the banner; the height setting sizes it (a tall or\n   portrait image, or the placeholder, never stretches the hero). */\n.banner__media { position: absolute; inset: 0; overflow: hidden; }'),
    ('sahil', 'assets/base.css', '.banner__content { position: relative; z-index: 1; display: flex; padding-block: 2.5rem; }',
      '.banner__content { position: relative; z-index: 1; display: flex; padding-block: 2.5rem; min-height: inherit; }')
  ) AS v(key, path, old, new) LOOP

    -- The library's copies, every version.
    FOR r IN
      SELECT l.version, convert_from(b.data, 'UTF8') AS content
      FROM library_theme_files l JOIN library_blobs b ON b.sha = l.sha
      WHERE l.key = p.key AND l.path = p.path AND position(p.old IN convert_from(b.data, 'UTF8')) > 0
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
      INSERT INTO theme_a11y_touched VALUES (r.store_id, r.theme_id);
    END LOOP;
  END LOOP;

  -- A new version number makes renderers reload the theme.
  UPDATE themes t SET version = t.version + 1, updated_at = now()
  FROM (SELECT DISTINCT store_id, theme_id FROM theme_a11y_touched) x
  WHERE t.store_id = x.store_id AND t.id = x.theme_id;
END $$;
-- +goose StatementEnd

-- +goose Down
-- Data fix: nothing to undo (edited files can be taken back from their history).
SELECT 1;
