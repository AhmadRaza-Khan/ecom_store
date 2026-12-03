-- Checkout UI extensions and app web pixels (specs-v2/43 §5, pass 4).
-- An app version ships extensions/checkout_ui/<handle>/ (JavaScript that
-- runs in a Web Worker on checkout, thank-you and order status pages and
-- draws only Sooquna's components) and extensions/pixels/<handle>/ (code
-- that runs in the customer events sandbox of module 26). Checkout
-- attributes (checkouts.attributes, from the cart) take what extensions
-- save too, and move to the order.

-- +goose Up
ALTER TABLE app_extensions DROP CONSTRAINT app_extensions_kind_check;
ALTER TABLE app_extensions ADD CONSTRAINT app_extensions_kind_check
  CHECK (kind IN ('theme_block', 'theme_embed', 'admin_link', 'function', 'checkout_ui', 'web_pixel'));

-- A store's choice for each checkout extension and pixel of the apps it
-- installed. Without a row an extension follows its default_on.
CREATE TABLE store_app_extensions (
  store_id   uuid NOT NULL REFERENCES stores (id),
  app_id     uuid NOT NULL,
  kind       text NOT NULL CHECK (kind IN ('checkout_ui', 'web_pixel')),
  handle     text NOT NULL,
  enabled    boolean NOT NULL,
  settings   jsonb NOT NULL DEFAULT '{}',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, app_id, kind, handle),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE TRIGGER store_app_extensions_set_updated_at BEFORE UPDATE ON store_app_extensions FOR EACH ROW EXECUTE FUNCTION set_updated_at();
ALTER TABLE store_app_extensions ENABLE ROW LEVEL SECURITY;
ALTER TABLE store_app_extensions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON store_app_extensions
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE store_app_extensions;
DELETE FROM app_extensions WHERE kind IN ('checkout_ui', 'web_pixel');
ALTER TABLE app_extensions DROP CONSTRAINT app_extensions_kind_check;
ALTER TABLE app_extensions ADD CONSTRAINT app_extensions_kind_check
  CHECK (kind IN ('theme_block', 'theme_embed', 'admin_link', 'function'));
