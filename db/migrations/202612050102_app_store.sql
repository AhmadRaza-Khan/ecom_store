-- Third-party apps (specs-v2/43, pass 5): public App Store listings with
-- review, merchants' ratings and reviews, the "Built for Sooquna" badge,
-- app charges billed on the merchant's Sooquna invoice, the developer's
-- share of them, and the ops kill switch per app and per version.

-- +goose Up

-- A partner app's App Store listing. Sooquna reviews it before it's listed
-- (app_listing_submissions); a release asking for scopes beyond
-- reviewed_scopes goes through review again.
CREATE TABLE app_listings (
  app_id                uuid PRIMARY KEY REFERENCES partner_apps (id) ON DELETE CASCADE,
  tagline               text NOT NULL DEFAULT '' CHECK (length(tagline) <= 100),
  description           text NOT NULL DEFAULT '' CHECK (length(description) <= 5000),
  categories            text[] NOT NULL DEFAULT '{}',
  languages             text[] NOT NULL DEFAULT '{}',
  video_url             text NOT NULL DEFAULT '',
  support_email         citext NOT NULL DEFAULT '',
  support_url           text NOT NULL DEFAULT '',
  privacy_url           text NOT NULL DEFAULT '',
  docs_url              text NOT NULL DEFAULT '',
  plans                 jsonb NOT NULL DEFAULT '[]',      -- [{name, kind, price_minor, currency, interval, trial_days, features}]
  status                text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'in_review', 'listed', 'rejected', 'delisted')),
  status_note           text NOT NULL DEFAULT '' CHECK (length(status_note) <= 2000),
  reviewed_scopes       text[] NOT NULL DEFAULT '{}',     -- the access Sooquna approved
  built_for_sooquna     boolean NOT NULL DEFAULT false,   -- the quality badge
  built_for_at          timestamptz,
  -- The developer's share of charges once their app revenue passes the
  -- free threshold (below it they keep all of it).
  revenue_share_percent numeric(5,2) NOT NULL DEFAULT 85 CHECK (revenue_share_percent BETWEEN 0 AND 100),
  listed_at             timestamptz,
  created_at            timestamptz NOT NULL DEFAULT now(),
  updated_at            timestamptz NOT NULL DEFAULT now(),
  version               integer NOT NULL DEFAULT 1
);
CREATE INDEX app_listings_status_idx ON app_listings (status);
CREATE TRIGGER app_listings_set_updated_at BEFORE UPDATE ON app_listings FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- The listing's icon and screenshots, kept here and served by Sooquna (no
-- third-party image addresses in merchants' admin).
CREATE TABLE app_listing_images (
  id           uuid PRIMARY KEY,
  app_id       uuid NOT NULL REFERENCES partner_apps (id) ON DELETE CASCADE,
  kind         text NOT NULL CHECK (kind IN ('icon', 'screenshot')),
  position     integer NOT NULL DEFAULT 0,
  alt          text NOT NULL DEFAULT '' CHECK (length(alt) <= 200),
  content      bytea NOT NULL,
  content_type text NOT NULL CHECK (content_type IN ('image/png', 'image/jpeg', 'image/webp')),
  sha256       text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX app_listing_images_app_idx ON app_listing_images (app_id, kind, position);
CREATE UNIQUE INDEX app_listing_images_icon_idx ON app_listing_images (app_id) WHERE kind = 'icon';

-- Each time the developer asks for the listing (or a release with more
-- access) to be reviewed: the automated checks and Sooquna's decision.
CREATE TABLE app_listing_submissions (
  id          uuid PRIMARY KEY,
  app_id      uuid NOT NULL REFERENCES partner_apps (id) ON DELETE CASCADE,
  version_id  uuid REFERENCES app_versions (id) ON DELETE SET NULL,
  scopes      text[] NOT NULL DEFAULT '{}',
  checks      jsonb NOT NULL DEFAULT '[]',                -- [{key, status, detail}]
  message     text NOT NULL DEFAULT '' CHECK (length(message) <= 2000),
  status      text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'withdrawn')),
  note        text NOT NULL DEFAULT '' CHECK (length(note) <= 2000),
  decided_by  text NOT NULL DEFAULT '',
  decided_at  timestamptz,
  created_by  uuid,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX app_listing_submissions_pending_idx ON app_listing_submissions (app_id) WHERE status = 'pending';
CREATE INDEX app_listing_submissions_status_idx ON app_listing_submissions (status, created_at);

-- Merchants' ratings and reviews (one per store and app, by stores that
-- installed it); the developer replies, Sooquna moderates.
CREATE TABLE app_reviews (
  id          uuid PRIMARY KEY,
  app_id      uuid NOT NULL REFERENCES partner_apps (id) ON DELETE CASCADE,
  store_id    uuid NOT NULL REFERENCES stores (id),
  author      text NOT NULL CHECK (length(author) BETWEEN 1 AND 100),  -- the store's name
  rating      smallint NOT NULL CHECK (rating BETWEEN 1 AND 5),
  body        text NOT NULL DEFAULT '' CHECK (length(body) <= 2000),
  reply       text NOT NULL DEFAULT '' CHECK (length(reply) <= 2000),
  replied_at  timestamptz,
  hidden      boolean NOT NULL DEFAULT false,
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (app_id, store_id)
);
CREATE TRIGGER app_reviews_set_updated_at BEFORE UPDATE ON app_reviews FOR EACH ROW EXECUTE FUNCTION set_updated_at();

REVOKE ALL ON app_listings, app_listing_images, app_listing_submissions, app_reviews FROM sooquna_app, sooquna_readonly;

-- The kill switch per version: stores move back to the newest version that
-- isn't switched off.
ALTER TABLE app_versions
  ADD COLUMN disabled_at timestamptz,
  ADD COLUMN disabled_reason text NOT NULL DEFAULT '';

-- What an app charges a store, approved by the merchant. Recurring and
-- usage charges are billed in arrears on the monthly apps bill (so an
-- uninstall stops them at the day); a one-time charge is billed once.
CREATE TABLE app_charges (
  store_id               uuid NOT NULL REFERENCES stores (id),
  id                     uuid NOT NULL,
  app_id                 uuid NOT NULL,
  kind                   text NOT NULL CHECK (kind IN ('recurring', 'usage', 'one_time')),
  name                   text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  price_minor            bigint NOT NULL DEFAULT 0 CHECK (price_minor >= 0),
  currency               text NOT NULL,
  "interval"             text NOT NULL DEFAULT '' CHECK ("interval" IN ('', 'month', 'year')),
  capped_amount_minor    bigint NOT NULL DEFAULT 0 CHECK (capped_amount_minor >= 0),  -- usage: the most a month
  terms                  text NOT NULL DEFAULT '' CHECK (length(terms) <= 500),       -- usage: what's charged for
  trial_days             integer NOT NULL DEFAULT 0 CHECK (trial_days BETWEEN 0 AND 365),
  test                   boolean NOT NULL DEFAULT false,                              -- never billed
  status                 text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'active', 'cancelled', 'declined', 'expired')),
  confirmation_url_token text NOT NULL,
  return_url             text NOT NULL,
  activated_at           timestamptz,
  trial_ends_at          timestamptz,
  cancelled_at           timestamptz,
  billed_through         timestamptz,   -- recurring: billed up to here; one-time: when it was billed
  decided_by             uuid,
  created_at             timestamptz NOT NULL DEFAULT now(),
  updated_at             timestamptz NOT NULL DEFAULT now(),
  version                integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, app_id) REFERENCES apps (store_id, id) ON DELETE CASCADE
);
CREATE INDEX app_charges_app_idx ON app_charges (store_id, app_id, status);
-- One plan at a time: approving a new recurring charge cancels the old one.
CREATE UNIQUE INDEX app_charges_recurring_idx ON app_charges (store_id, app_id) WHERE kind = 'recurring' AND status = 'active';
CREATE TRIGGER app_charges_set_updated_at BEFORE UPDATE ON app_charges FOR EACH ROW EXECUTE FUNCTION set_updated_at();
ALTER TABLE app_charges ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_charges FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON app_charges
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

CREATE TABLE app_usage_records (
  store_id          uuid NOT NULL REFERENCES stores (id),
  id                uuid NOT NULL,
  charge_id         uuid NOT NULL,
  description       text NOT NULL CHECK (length(description) BETWEEN 1 AND 255),
  amount_minor      bigint NOT NULL CHECK (amount_minor > 0),
  idempotency_key   text NOT NULL DEFAULT '' CHECK (length(idempotency_key) <= 100),
  billed_invoice_id uuid,
  created_at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, charge_id) REFERENCES app_charges (store_id, id) ON DELETE CASCADE
);
CREATE INDEX app_usage_records_charge_idx ON app_usage_records (store_id, charge_id, created_at);
CREATE UNIQUE INDEX app_usage_records_key_idx ON app_usage_records (store_id, charge_id, idempotency_key) WHERE idempotency_key <> '';
ALTER TABLE app_usage_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE app_usage_records FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON app_usage_records
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- The monthly apps bill: one platform invoice a store a month.
ALTER TABLE platform_invoices DROP CONSTRAINT platform_invoices_kind_check;
ALTER TABLE platform_invoices ADD CONSTRAINT platform_invoices_kind_check CHECK (kind IN ('subscription', 'renewal', 'manual', 'purchase', 'apps'));
CREATE UNIQUE INDEX platform_invoices_apps_idx ON platform_invoices (store_id, period_start) WHERE kind = 'apps';

-- Developers earn their share of each app's lines on a paid apps bill (one
-- row per app and invoice); gross_minor is what the merchant paid for it.
ALTER TABLE partner_earnings DROP CONSTRAINT partner_earnings_source_check;
ALTER TABLE partner_earnings ADD CONSTRAINT partner_earnings_source_check CHECK (source IN ('referral', 'theme', 'app'));
ALTER TABLE partner_earnings ADD COLUMN gross_minor bigint;
DROP INDEX partner_earnings_invoice_idx;
CREATE UNIQUE INDEX partner_earnings_invoice_idx ON partner_earnings (platform_invoice_id) WHERE platform_invoice_id IS NOT NULL AND source <> 'app';
CREATE UNIQUE INDEX partner_earnings_app_idx ON partner_earnings (platform_invoice_id, source_ref) WHERE source = 'app';

-- +goose Down
DROP INDEX partner_earnings_app_idx;
DROP INDEX partner_earnings_invoice_idx;
DELETE FROM partner_earnings WHERE source = 'app';
CREATE UNIQUE INDEX partner_earnings_invoice_idx ON partner_earnings (platform_invoice_id) WHERE platform_invoice_id IS NOT NULL;
ALTER TABLE partner_earnings DROP COLUMN gross_minor;
ALTER TABLE partner_earnings DROP CONSTRAINT partner_earnings_source_check;
ALTER TABLE partner_earnings ADD CONSTRAINT partner_earnings_source_check CHECK (source IN ('referral', 'theme'));
DROP INDEX platform_invoices_apps_idx;
DELETE FROM platform_payments WHERE invoice_id IN (SELECT id FROM platform_invoices WHERE kind = 'apps');
DELETE FROM platform_invoices WHERE kind = 'apps';
ALTER TABLE platform_invoices DROP CONSTRAINT platform_invoices_kind_check;
ALTER TABLE platform_invoices ADD CONSTRAINT platform_invoices_kind_check CHECK (kind IN ('subscription', 'renewal', 'manual', 'purchase'));
DROP TABLE app_usage_records;
DROP TABLE app_charges;
ALTER TABLE app_versions DROP COLUMN disabled_reason, DROP COLUMN disabled_at;
DROP TABLE app_reviews;
DROP TABLE app_listing_submissions;
DROP TABLE app_listing_images;
DROP TABLE app_listings;
