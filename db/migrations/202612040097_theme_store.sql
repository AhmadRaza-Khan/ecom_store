-- Theme store (specs-v2/47 §3). Partners list themes; each version they
-- submit is checked automatically, then reviewed by Sooquna (ops console).
-- An approved version is loaded into the theme library (library_themes,
-- owned by the partner's organization), so stores install and update it
-- like a first-party theme. Paid themes are bought once per store with a
-- platform invoice (29): the store gets a license, the partner a share of
-- the sale (partner_earnings), and the store can get its money back within
-- the refund window if it never published the theme.
--
-- Listings, versions and reviews are platform data (sooquna_platform);
-- stores read listings, and their licenses are tenant data.

-- +goose Up
ALTER TABLE library_themes
  ADD COLUMN partner_org_id uuid REFERENCES organizations (id),   -- NULL: Sooquna's own
  ADD COLUMN changelog text NOT NULL DEFAULT '';

CREATE TABLE theme_store_listings (
  id                    uuid PRIMARY KEY,
  partner_org_id        uuid REFERENCES organizations (id),         -- NULL: Sooquna's own themes
  theme_key             text NOT NULL UNIQUE CHECK (theme_key ~ '^[a-z0-9-]{2,40}$'),
  name                  text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  tagline               text NOT NULL DEFAULT '' CHECK (length(tagline) <= 140),
  description           text NOT NULL DEFAULT '' CHECK (length(description) <= 5000),
  price_minor           bigint NOT NULL DEFAULT 0 CHECK (price_minor >= 0),
  currency              char(3) NOT NULL DEFAULT 'QAR',
  industries            text[] NOT NULL DEFAULT '{}',
  catalog_size          text NOT NULL DEFAULT 'any' CHECK (catalog_size IN ('small', 'medium', 'large', 'any')),
  features              text[] NOT NULL DEFAULT '{}',
  presets               jsonb NOT NULL DEFAULT '[]',                -- [{name, demo_store_id}]
  demo_store_ids        uuid[] NOT NULL DEFAULT '{}',
  docs_url              text NOT NULL DEFAULT '',
  support_email         text NOT NULL DEFAULT '',
  support_url           text NOT NULL DEFAULT '',
  revenue_share_percent numeric(5,2) NOT NULL DEFAULT 80 CHECK (revenue_share_percent BETWEEN 0 AND 100),
  status                text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'listed', 'delisted')),
  status_note           text NOT NULL DEFAULT '',                   -- why ops delisted it
  listed_at             timestamptz,
  created_by            uuid,
  version               integer NOT NULL DEFAULT 1,
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX theme_store_listings_partner_idx ON theme_store_listings (partner_org_id);
CREATE TRIGGER theme_store_listings_set_updated_at BEFORE UPDATE ON theme_store_listings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- A submitted version: its files are in the library (latest = false until
-- approved), its automated checks and the reviewer's checklist here.
CREATE TABLE theme_store_versions (
  id           uuid PRIMARY KEY,
  listing_id   uuid NOT NULL REFERENCES theme_store_listings (id) ON DELETE CASCADE,
  version      text NOT NULL CHECK (version ~ '^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$'),
  changelog    text NOT NULL DEFAULT '' CHECK (length(changelog) <= 5000),
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn')),
  checks       jsonb NOT NULL DEFAULT '[]',   -- automated: [{key, status, detail}]
  review       jsonb NOT NULL DEFAULT '{}',   -- the reviewer's checklist
  review_notes text NOT NULL DEFAULT '',
  file_count   integer NOT NULL DEFAULT 0,
  size_bytes   bigint NOT NULL DEFAULT 0,
  submitted_by uuid,
  submitted_at timestamptz NOT NULL DEFAULT now(),
  reviewed_by  text NOT NULL DEFAULT '',
  reviewed_at  timestamptz,
  UNIQUE (listing_id, version)
);
CREATE UNIQUE INDEX theme_store_versions_pending_idx ON theme_store_versions (listing_id) WHERE status = 'pending';
CREATE INDEX theme_store_versions_queue_idx ON theme_store_versions (submitted_at) WHERE status = 'pending';

-- One review per store and theme, from stores that installed it.
CREATE TABLE theme_store_reviews (
  id            uuid PRIMARY KEY,
  listing_id    uuid NOT NULL REFERENCES theme_store_listings (id) ON DELETE CASCADE,
  store_id      uuid NOT NULL REFERENCES stores (id),
  author        text NOT NULL CHECK (length(author) BETWEEN 1 AND 100),  -- the store's name
  rating        smallint NOT NULL CHECK (rating BETWEEN 1 AND 5),
  body          text NOT NULL DEFAULT '' CHECK (length(body) <= 2000),
  partner_reply text NOT NULL DEFAULT '' CHECK (length(partner_reply) <= 2000),
  hidden        boolean NOT NULL DEFAULT false,                         -- ops moderation
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (listing_id, store_id)
);
CREATE TRIGGER theme_store_reviews_set_updated_at BEFORE UPDATE ON theme_store_reviews FOR EACH ROW EXECUTE FUNCTION set_updated_at();

REVOKE INSERT, UPDATE, DELETE ON theme_store_listings, theme_store_versions FROM sooquna_app;
REVOKE ALL ON theme_store_reviews FROM sooquna_app;

-- Sooquna's own themes are listed (free) from the start.
INSERT INTO theme_store_listings (id, theme_key, name, tagline, industries, catalog_size, features, status, listed_at) VALUES
  ('01a2a000-0000-7000-8000-000000000001', 'sahil', 'Sahil', 'Image-led theme for fashion and lifestyle brands.',
   '{fashion,lifestyle,beauty}', 'medium', '{rtl_native,cart_drawer,quick_view,mega_menu,cod_badges}', 'listed', now()),
  ('01a2a000-0000-7000-8000-000000000002', 'sufra', 'Sufra', 'Menu-style theme for home kitchens, sweets, cafés and groceries.',
   '{food,grocery}', 'small', '{rtl_native,quick_buy,sticky_category_menu,delivery_info}', 'listed', now()),
  ('01a2a000-0000-7000-8000-000000000003', 'anbar', 'Anbar', 'Boutique theme for oud, fragrance, beauty and gifting.',
   '{fragrance,beauty,gifts}', 'small', '{rtl_native,cart_drawer,occasion_collections}', 'listed', now()),
  ('01a2a000-0000-7000-8000-000000000004', 'dukkan', 'Dukkan', 'Dense, practical theme for electronics and large catalogues.',
   '{electronics,general}', 'large', '{rtl_native,mega_menu,sidebar_filters,compare,quick_buy}', 'listed', now());

-- Licenses: a store bought a theme (tenant data).
CREATE TABLE theme_licenses (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  listing_id    uuid NOT NULL REFERENCES theme_store_listings (id),
  theme_key     text NOT NULL,
  price_minor   bigint NOT NULL CHECK (price_minor >= 0),
  currency      char(3) NOT NULL,
  invoice_id    uuid,
  purchased_at  timestamptz NOT NULL DEFAULT now(),
  published_at  timestamptz,                   -- first time a copy went live (ends the refund right)
  refunded_at   timestamptz,
  refund_reason text NOT NULL DEFAULT '',
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX theme_licenses_active_idx ON theme_licenses (store_id, theme_key) WHERE refunded_at IS NULL;
ALTER TABLE theme_licenses ENABLE ROW LEVEL SECURITY;
ALTER TABLE theme_licenses FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON theme_licenses
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- Billing: one-off purchases (a theme now; apps later) are checkouts and
-- invoices of their own kind, with what was bought in purpose/purpose_ref.
ALTER TABLE platform_invoices DROP CONSTRAINT platform_invoices_kind_check;
ALTER TABLE platform_invoices ADD CONSTRAINT platform_invoices_kind_check CHECK (kind IN ('subscription', 'renewal', 'manual', 'purchase'));
ALTER TABLE billing_checkouts DROP CONSTRAINT billing_checkouts_kind_check;
ALTER TABLE billing_checkouts ADD CONSTRAINT billing_checkouts_kind_check
  CHECK (kind IN ('subscribe', 'change_plan', 'reactivate', 'update_card', 'purchase'));
ALTER TABLE billing_checkouts ALTER COLUMN plan_id DROP NOT NULL,
  ADD COLUMN purpose text,                     -- purchase: what's bought ('theme')
  ADD COLUMN purpose_ref uuid,                 -- and which (the listing)
  ADD CONSTRAINT billing_checkouts_purchase_check CHECK ((kind = 'purchase') = (purpose IS NOT NULL AND plan_id IS NULL));

-- Partner earnings from sales (not only referrals); a sale's share is paid
-- out only after its refund window.
ALTER TABLE partner_earnings
  ADD COLUMN source text NOT NULL DEFAULT 'referral' CHECK (source IN ('referral', 'theme')),
  ADD COLUMN source_ref uuid,                  -- the theme listing
  ADD COLUMN payable_after timestamptz;

-- +goose Down
ALTER TABLE partner_earnings DROP COLUMN payable_after, DROP COLUMN source_ref, DROP COLUMN source;
DELETE FROM billing_checkouts WHERE kind = 'purchase';
DELETE FROM platform_payments WHERE invoice_id IN (SELECT id FROM platform_invoices WHERE kind = 'purchase');
DELETE FROM platform_invoices WHERE kind = 'purchase';
ALTER TABLE billing_checkouts DROP CONSTRAINT billing_checkouts_purchase_check, DROP COLUMN purpose_ref, DROP COLUMN purpose;
ALTER TABLE billing_checkouts ALTER COLUMN plan_id SET NOT NULL;
ALTER TABLE billing_checkouts DROP CONSTRAINT billing_checkouts_kind_check;
ALTER TABLE billing_checkouts ADD CONSTRAINT billing_checkouts_kind_check CHECK (kind IN ('subscribe', 'change_plan', 'reactivate', 'update_card'));
ALTER TABLE platform_invoices DROP CONSTRAINT platform_invoices_kind_check;
ALTER TABLE platform_invoices ADD CONSTRAINT platform_invoices_kind_check CHECK (kind IN ('subscription', 'renewal', 'manual'));
DROP TABLE theme_licenses;
DROP TABLE theme_store_reviews;
DROP TABLE theme_store_versions;
DROP TABLE theme_store_listings;
ALTER TABLE library_themes DROP COLUMN changelog, DROP COLUMN partner_org_id;
