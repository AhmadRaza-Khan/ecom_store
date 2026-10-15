-- Courier-calculated shipping rates (specs 14 §1, §6): the price is the
-- courier's live quote for the parcel, with the merchant's markup; the
-- fallback is shown when the courier doesn't answer in time.

-- +goose Up
ALTER TYPE shipping_rate_type ADD VALUE IF NOT EXISTS 'carrier';
ALTER TABLE shipping_rates
  ADD COLUMN carrier          text CHECK (carrier IN ('aramex', 'dhl_express', 'nbox')),
  ADD COLUMN carrier_service  text NOT NULL DEFAULT '',
  ADD COLUMN markup_percent   integer NOT NULL DEFAULT 0 CHECK (markup_percent BETWEEN -5000 AND 50000), -- hundredths of a percent
  ADD COLUMN markup_fixed     bigint NOT NULL DEFAULT 0 CHECK (markup_fixed >= 0),                        -- minor units
  ADD COLUMN carrier_fallback bigint CHECK (carrier_fallback >= 0);                                         -- minor units; NULL: hide

-- +goose Down
DELETE FROM shipping_rates WHERE carrier IS NOT NULL;
ALTER TABLE shipping_rates DROP COLUMN carrier, DROP COLUMN carrier_service, DROP COLUMN markup_percent, DROP COLUMN markup_fixed,
  DROP COLUMN carrier_fallback;
