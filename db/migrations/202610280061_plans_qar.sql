-- Plans in Qatari riyals (specs 29, business decision 2026-10-28): three
-- plans on sale, Basic 65, Grow 170 and Advanced 950 QAR a month, and
-- Enterprise by quote (on the website, not a plan). Starter is no longer
-- sold: its stores move to Basic, which includes everything Starter had.
-- Platform billing isn't charging yet (spec 29), so prices change in place
-- rather than as new plan versions: no subscriber has paid a USD price.

-- +goose Up
UPDATE plans SET currency = 'QAR', price_minor = CASE family
    WHEN 'basic' THEN 6500 WHEN 'grow' THEN 17000 WHEN 'advanced' THEN 95000 END
  WHERE family IN ('basic', 'grow', 'advanced') AND interval = 'month';
-- Yearly prices (if any were created): ten months, two free (spec 29).
UPDATE plans SET currency = 'QAR', price_minor = CASE family
    WHEN 'basic' THEN 65000 WHEN 'grow' THEN 170000 WHEN 'advanced' THEN 950000 END
  WHERE family IN ('basic', 'grow', 'advanced') AND interval = 'year';

UPDATE subscriptions SET plan_id = (SELECT id FROM plans WHERE key = 'basic'), updated_at = now()
  WHERE plan_id IN (SELECT id FROM plans WHERE family = 'starter');
UPDATE plans SET active = false, visible_public = false WHERE family = 'starter';

-- The free development plan, and any plan made from now on, is in riyals too.
UPDATE plans SET currency = 'QAR' WHERE family = 'development';
ALTER TABLE plans ALTER COLUMN currency SET DEFAULT 'QAR';

-- +goose Down
ALTER TABLE plans ALTER COLUMN currency SET DEFAULT 'USD';
UPDATE plans SET currency = 'USD' WHERE family = 'development';
UPDATE plans SET active = true, visible_public = true WHERE key = 'starter';
UPDATE plans SET currency = 'USD', price_minor = CASE family
    WHEN 'basic' THEN 1900 WHEN 'grow' THEN 4900 WHEN 'advanced' THEN 14900 END
  WHERE family IN ('basic', 'grow', 'advanced') AND interval = 'month';
UPDATE plans SET currency = 'USD', price_minor = CASE family
    WHEN 'basic' THEN 19000 WHEN 'grow' THEN 49000 WHEN 'advanced' THEN 149000 END
  WHERE family IN ('basic', 'grow', 'advanced') AND interval = 'year';
-- Stores moved to Basic stay on Basic.
