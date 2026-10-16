-- Marketing (specs 27): abandoned checkout recovery, automations, email
-- campaigns with consent and one-click unsubscribe, product feeds, SEO
-- verification.

-- +goose Up
-- Abandoned checkout reminders (settings live in Store features).
ALTER TABLE checkouts ADD COLUMN recovery_step integer NOT NULL DEFAULT 0;
ALTER TABLE checkouts ADD COLUMN recovery_sent_at timestamptz;
ALTER TABLE checkouts ADD COLUMN recovery_clicked_at timestamptz;
ALTER TABLE checkouts ADD COLUMN recovery_code text;
CREATE INDEX checkouts_recovery_idx ON checkouts (abandoned_at) WHERE status = 'open' AND abandoned_at IS NOT NULL AND recovery_step < 3;

-- One-off codes (recovery, campaigns): expire and are used once.
ALTER TABLE discount_codes ADD COLUMN expires_at timestamptz;
ALTER TABLE discount_codes ADD COLUMN max_uses integer CHECK (max_uses > 0);
-- Discounts the platform keeps for a feature ("abandoned_recovery").
ALTER TABLE discounts ADD COLUMN system_key text;
CREATE UNIQUE INDEX discounts_system_key_idx ON discounts (store_id, system_key) WHERE system_key IS NOT NULL;

-- Automations: trigger → steps (wait, condition, action).
CREATE TABLE marketing_flows (
  store_id   uuid NOT NULL REFERENCES stores (id),
  id         uuid NOT NULL,
  name       text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
  recipe     text NOT NULL DEFAULT '',             -- welcome | thank_you | win_back | birthday | custom
  status     text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'paused')),
  trigger    jsonb NOT NULL,                       -- {type, days?}
  steps      jsonb NOT NULL DEFAULT '[]',          -- [{type: wait|condition|send_email|add_tag|issue_discount|notify_staff, ...}]
  stats      jsonb NOT NULL DEFAULT '{}',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  version    integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE TRIGGER marketing_flows_set_updated_at BEFORE UPDATE ON marketing_flows FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE marketing_flow_runs (
  store_id    uuid NOT NULL REFERENCES stores (id),
  id          uuid NOT NULL,
  flow_id     uuid NOT NULL,
  customer_id uuid NOT NULL,
  trigger_ref text NOT NULL DEFAULT '',            -- order id etc.: one run per trigger
  step_index  integer NOT NULL DEFAULT 0,
  status      text NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'done', 'stopped', 'failed')),
  next_run_at timestamptz NOT NULL DEFAULT now(),
  context     jsonb NOT NULL DEFAULT '{}',
  error       text NOT NULL DEFAULT '',
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id),
  UNIQUE (store_id, flow_id, customer_id, trigger_ref),
  FOREIGN KEY (store_id, flow_id) REFERENCES marketing_flows (store_id, id) ON DELETE CASCADE
);
CREATE INDEX marketing_flow_runs_due_idx ON marketing_flow_runs (next_run_at) WHERE status = 'waiting';

-- Email campaigns.
CREATE TABLE campaigns (
  store_id       uuid NOT NULL REFERENCES stores (id),
  id             uuid NOT NULL,
  name           text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
  subject        text NOT NULL DEFAULT '' CHECK (length(subject) <= 200),
  preheader      text NOT NULL DEFAULT '' CHECK (length(preheader) <= 200),
  content        jsonb NOT NULL DEFAULT '{"blocks": []}',
  locale         text NOT NULL DEFAULT 'en',
  segment_id     uuid,                             -- NULL: every subscriber
  exclude_recent_days integer NOT NULL DEFAULT 0 CHECK (exclude_recent_days BETWEEN 0 AND 365),
  status         text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'scheduled', 'sending', 'sent', 'cancelled')),
  scheduled_at   timestamptz,
  sent_at        timestamptz,
  stats          jsonb NOT NULL DEFAULT '{}',       -- {error} when a send couldn't start
  created_by     text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  version        integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX campaigns_list_idx ON campaigns (store_id, created_at DESC);
CREATE INDEX campaigns_due_idx ON campaigns (scheduled_at) WHERE status = 'scheduled';
CREATE TRIGGER campaigns_set_updated_at BEFORE UPDATE ON campaigns FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Every marketing email (campaigns and automations): delivery, opens,
-- clicks, unsubscribes and the order it led to (click within 5 days).
-- Frequency caps read it per customer.
CREATE TABLE marketing_messages (
  store_id            uuid NOT NULL REFERENCES stores (id),
  id                  uuid NOT NULL,
  campaign_id         uuid,
  flow_id             uuid,
  flow_step           integer,
  customer_id         uuid NOT NULL,
  email               citext NOT NULL,
  locale              text NOT NULL DEFAULT 'en',
  token               text NOT NULL,             -- opens, clicks, unsubscribe
  vars                jsonb NOT NULL DEFAULT '{}', -- merge values (discount code)
  status              text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'sent', 'failed', 'suppressed')),
  provider_id         text,
  error               text NOT NULL DEFAULT '',
  created_at          timestamptz NOT NULL DEFAULT now(),
  sent_at             timestamptz,
  opened_at           timestamptz,
  clicked_at          timestamptz,
  unsubscribed_at     timestamptz,
  attributed_order_id uuid,
  attributed_total    bigint NOT NULL DEFAULT 0,
  PRIMARY KEY (store_id, id),
  FOREIGN KEY (store_id, campaign_id) REFERENCES campaigns (store_id, id) ON DELETE CASCADE,
  FOREIGN KEY (store_id, flow_id) REFERENCES marketing_flows (store_id, id) ON DELETE CASCADE,
  CHECK ((campaign_id IS NULL) <> (flow_id IS NULL))
);
CREATE UNIQUE INDEX marketing_messages_token_idx ON marketing_messages (token);
CREATE UNIQUE INDEX marketing_messages_campaign_idx ON marketing_messages (store_id, campaign_id, customer_id) WHERE campaign_id IS NOT NULL;
CREATE INDEX marketing_messages_queue_idx ON marketing_messages (store_id, campaign_id) WHERE status = 'queued';
CREATE INDEX marketing_messages_flow_idx ON marketing_messages (store_id, flow_id) WHERE flow_id IS NOT NULL;
CREATE INDEX marketing_messages_customer_idx ON marketing_messages (store_id, customer_id, sent_at DESC);
CREATE INDEX marketing_messages_month_idx ON marketing_messages (store_id, sent_at) WHERE sent_at IS NOT NULL;

-- Product feeds (Google, Meta, TikTok, Snapchat).
CREATE TABLE feeds (
  store_id      uuid NOT NULL REFERENCES stores (id),
  id            uuid NOT NULL,
  channel       text NOT NULL CHECK (channel IN ('google', 'meta', 'tiktok', 'snapchat')),
  name          text NOT NULL,
  locale        text NOT NULL DEFAULT 'en',
  country       text NOT NULL DEFAULT '',
  token         text NOT NULL,
  settings      jsonb NOT NULL DEFAULT '{}',     -- {include_out_of_stock, brand_fallback, google_category}
  last_built_at timestamptz,
  last_items    integer NOT NULL DEFAULT 0,
  created_at    timestamptz NOT NULL DEFAULT now(),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE UNIQUE INDEX feeds_token_idx ON feeds (token);
CREATE TRIGGER feeds_set_updated_at BEFORE UPDATE ON feeds FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- Search Console and other site verification tags (Preferences).
ALTER TABLE online_store_prefs ADD COLUMN verification_tags jsonb NOT NULL DEFAULT '{}'; -- {google, bing, meta, pinterest}

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['marketing_flows', 'marketing_flow_runs', 'campaigns', 'marketing_messages', 'feeds']
  LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format($p$CREATE POLICY tenant_isolation ON %I
      USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
      WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)$p$, t);
  END LOOP;
END $$;
-- +goose StatementEnd

-- Lookups by public token (feeds, campaign links) before the store is known.
-- +goose StatementBegin
CREATE FUNCTION feed_by_token(p_token text) RETURNS TABLE (store_id uuid, id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, id FROM feeds WHERE token = p_token
$$;
CREATE FUNCTION marketing_message_by_token(p_token text) RETURNS TABLE (store_id uuid, id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT store_id, id FROM marketing_messages WHERE token = p_token
$$;
-- +goose StatementEnd
GRANT EXECUTE ON FUNCTION feed_by_token(text), marketing_message_by_token(text) TO sooquna_app;

-- Marketing emails a month per plan (campaigns and automations).
UPDATE plans SET limits = limits || jsonb_build_object('marketing_emails', CASE key
  WHEN 'starter' THEN 2500 WHEN 'basic' THEN 10000 WHEN 'grow' THEN 25000 WHEN 'advanced' THEN 100000 ELSE 500 END);

-- +goose Down
UPDATE plans SET limits = limits - 'marketing_emails';
DROP FUNCTION marketing_message_by_token(text);
DROP FUNCTION feed_by_token(text);
ALTER TABLE online_store_prefs DROP COLUMN verification_tags;
DROP TABLE feeds;
DROP TABLE marketing_messages;
DROP TABLE campaigns;
DROP TABLE marketing_flow_runs;
DROP TABLE marketing_flows;
DROP INDEX discounts_system_key_idx;
ALTER TABLE discounts DROP COLUMN system_key;
ALTER TABLE discount_codes DROP COLUMN max_uses;
ALTER TABLE discount_codes DROP COLUMN expires_at;
DROP INDEX checkouts_recovery_idx;
ALTER TABLE checkouts DROP COLUMN recovery_code;
ALTER TABLE checkouts DROP COLUMN recovery_clicked_at;
ALTER TABLE checkouts DROP COLUMN recovery_sent_at;
ALTER TABLE checkouts DROP COLUMN recovery_step;
