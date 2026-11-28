-- Product reviews, V2 (specs-v2/48): photos and videos, store reviews,
-- spam, featured reviews, imports, the order line that verifies a review,
-- a photo-review reward, and requests on WhatsApp too.

-- +goose Up
ALTER TABLE product_reviews
  ADD COLUMN kind text NOT NULL DEFAULT 'product' CHECK (kind IN ('product', 'store')),
  ADD COLUMN order_line_id uuid,
  ADD COLUMN featured boolean NOT NULL DEFAULT false,
  ADD COLUMN spam_reasons text[] NOT NULL DEFAULT '{}',
  ADD COLUMN reward_code text,
  ADD COLUMN published_at timestamptz,
  ADD COLUMN version integer NOT NULL DEFAULT 1;
ALTER TABLE product_reviews ALTER COLUMN product_id DROP NOT NULL;
ALTER TABLE product_reviews ADD CONSTRAINT product_reviews_kind_product CHECK ((kind = 'store') = (product_id IS NULL));
ALTER TABLE product_reviews DROP CONSTRAINT product_reviews_status_check;
ALTER TABLE product_reviews ADD CONSTRAINT product_reviews_status_check CHECK (status IN ('pending', 'published', 'rejected', 'spam'));
ALTER TABLE product_reviews DROP CONSTRAINT product_reviews_source_check;
ALTER TABLE product_reviews ADD CONSTRAINT product_reviews_source_check CHECK (source IN ('storefront', 'request', 'import', 'api'));
UPDATE product_reviews SET published_at = coalesce(moderated_at, created_at) WHERE status = 'published';
CREATE UNIQUE INDEX product_reviews_store_author_idx ON product_reviews (store_id, author_email) WHERE kind = 'store' AND author_email IS NOT NULL;
CREATE INDEX product_reviews_featured_idx ON product_reviews (store_id, published_at DESC) WHERE featured AND status = 'published';
CREATE INDEX product_reviews_ip_idx ON product_reviews (store_id, ip, created_at) WHERE ip IS NOT NULL;

-- Photos and videos customers add; shown once approved.
CREATE TABLE review_media (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  review_id  uuid NOT NULL,
  asset_id   uuid NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('image', 'video')),
  status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected')),
  position   integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, review_id) REFERENCES product_reviews (store_id, id) ON DELETE CASCADE
);
CREATE INDEX review_media_review_idx ON review_media (store_id, review_id, position);
CREATE INDEX review_media_pending_idx ON review_media (store_id, created_at) WHERE status = 'pending';

-- Requests by WhatsApp for orders without an email.
ALTER TABLE review_requests ALTER COLUMN email DROP NOT NULL;
ALTER TABLE review_requests
  ADD COLUMN phone text,
  ADD COLUMN channel text NOT NULL DEFAULT 'email' CHECK (channel IN ('email', 'whatsapp'));

-- Moderation is its own permission now (specs-v2/48 §2, 03): roles that
-- could see or edit products keep doing the same with reviews.
UPDATE roles SET permissions = array_append(permissions, 'reviews.view')
  WHERE 'products.view' = ANY (permissions) AND NOT 'reviews.view' = ANY (permissions);
UPDATE roles SET permissions = array_append(permissions, 'reviews.moderate')
  WHERE 'products.edit' = ANY (permissions) AND NOT 'reviews.moderate' = ANY (permissions);

ALTER TABLE review_media ENABLE ROW LEVEL SECURITY;
ALTER TABLE review_media FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON review_media
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
UPDATE roles SET permissions = array_remove(array_remove(permissions, 'reviews.view'), 'reviews.moderate');
ALTER TABLE review_requests DROP COLUMN channel, DROP COLUMN phone;
DELETE FROM review_requests WHERE email IS NULL;
ALTER TABLE review_requests ALTER COLUMN email SET NOT NULL;
DROP TABLE review_media;
DROP INDEX product_reviews_ip_idx;
DROP INDEX product_reviews_featured_idx;
DROP INDEX product_reviews_store_author_idx;
DELETE FROM product_reviews WHERE kind = 'store';
UPDATE product_reviews SET status = 'rejected' WHERE status = 'spam';
UPDATE product_reviews SET source = 'storefront' WHERE source = 'api';
ALTER TABLE product_reviews DROP CONSTRAINT product_reviews_source_check;
ALTER TABLE product_reviews ADD CONSTRAINT product_reviews_source_check CHECK (source IN ('storefront', 'request', 'import'));
ALTER TABLE product_reviews DROP CONSTRAINT product_reviews_status_check;
ALTER TABLE product_reviews ADD CONSTRAINT product_reviews_status_check CHECK (status IN ('pending', 'published', 'rejected'));
ALTER TABLE product_reviews DROP CONSTRAINT product_reviews_kind_product;
ALTER TABLE product_reviews ALTER COLUMN product_id SET NOT NULL;
ALTER TABLE product_reviews DROP COLUMN version, DROP COLUMN published_at, DROP COLUMN reward_code, DROP COLUMN spam_reasons,
  DROP COLUMN featured, DROP COLUMN order_line_id, DROP COLUMN kind;
