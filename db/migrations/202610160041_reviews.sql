-- Product reviews (specs 39 "reviews", 27 §7): ratings with verified-buyer
-- badges, moderated before they show (or published by the store's rule),
-- merchant replies, helpful votes, and review requests after delivery.

-- +goose Up
CREATE TABLE product_reviews (
  store_id        uuid NOT NULL REFERENCES stores (id),
  id              uuid NOT NULL,
  product_id      uuid NOT NULL,
  customer_id     uuid,
  order_id        uuid,                  -- the purchase that verified it
  author_name     text NOT NULL CHECK (length(author_name) BETWEEN 1 AND 80),
  author_email    citext,
  rating          smallint NOT NULL CHECK (rating BETWEEN 1 AND 5),
  title           text NOT NULL DEFAULT '' CHECK (length(title) <= 150),
  body            text NOT NULL DEFAULT '' CHECK (length(body) <= 5000),
  locale          text NOT NULL DEFAULT 'en',
  verified_buyer  boolean NOT NULL DEFAULT false,
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'published', 'rejected')),
  reply           text NOT NULL DEFAULT '' CHECK (length(reply) <= 2000),
  replied_at      timestamptz,
  helpful_count   integer NOT NULL DEFAULT 0,
  unhelpful_count integer NOT NULL DEFAULT 0,
  source          text NOT NULL DEFAULT 'storefront' CHECK (source IN ('storefront', 'request', 'import')),
  ip              inet,
  moderated_by    text NOT NULL DEFAULT '',
  moderated_at    timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, product_id) REFERENCES products (store_id, id) ON DELETE CASCADE
);
-- One review per buyer per product.
CREATE UNIQUE INDEX product_reviews_author_idx ON product_reviews (store_id, product_id, author_email) WHERE author_email IS NOT NULL;
CREATE INDEX product_reviews_product_idx ON product_reviews (store_id, product_id, status, created_at DESC);
CREATE INDEX product_reviews_status_idx ON product_reviews (store_id, status, created_at DESC);
CREATE TRIGGER product_reviews_set_updated_at BEFORE UPDATE ON product_reviews FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE review_votes (
  store_id   uuid NOT NULL,
  review_id  uuid NOT NULL,
  voter      text NOT NULL,              -- customer id, or a hash of the visitor
  helpful    boolean NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, review_id, voter),
  FOREIGN KEY (store_id, review_id) REFERENCES product_reviews (store_id, id) ON DELETE CASCADE
);

-- "How was your order?" emails after delivery; the token lets the buyer
-- review without signing in, as a verified buyer.
CREATE TABLE review_requests (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  order_id    uuid NOT NULL,
  email       citext NOT NULL,
  token_hash  bytea NOT NULL,
  send_at     timestamptz NOT NULL,
  sent_at     timestamptz,
  used_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, order_id)
);
CREATE INDEX review_requests_due_idx ON review_requests (send_at) WHERE sent_at IS NULL;
CREATE UNIQUE INDEX review_requests_token_idx ON review_requests (token_hash);

-- The published average, kept on the product for cards and search.
ALTER TABLE products ADD COLUMN rating numeric(3, 2);
ALTER TABLE products ADD COLUMN rating_count integer NOT NULL DEFAULT 0;

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['product_reviews', 'review_votes', 'review_requests']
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
ALTER TABLE products DROP COLUMN rating_count;
ALTER TABLE products DROP COLUMN rating;
DROP TABLE review_requests;
DROP TABLE review_votes;
DROP TABLE product_reviews;
