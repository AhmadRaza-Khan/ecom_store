-- One address shape for every country (specs 10 §1): address line 1 and 2,
-- city, state/province, postal code, country — what couriers, payment
-- providers and tax services everywhere accept. The country-specific parts
-- some forms used (Qatar zone/street/building, Kuwait block, Saudi national
-- address numbers, …) are folded into the two address lines and dropped.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION pg_temp.fold_address(a jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN a IS NULL OR coalesce(a->'extra', '{}'::jsonb) = '{}'::jsonb OR jsonb_typeof(a->'extra') <> 'object' THEN a
  ELSE a || jsonb_build_object(
    'address1', concat_ws(', ',
      nullif(trim(concat_ws(' ', 'Building', nullif(a->'extra'->>'building', ''))), 'Building'),
      nullif(trim(concat_ws(' ', 'Building', nullif(a->'extra'->>'building_number', ''))), 'Building'),
      nullif(trim(concat_ws(' ', 'House', nullif(a->'extra'->>'house', ''))), 'House'),
      nullif(trim(concat_ws(' ', 'Street', nullif(a->'extra'->>'street', ''))), 'Street'),
      nullif(trim(concat_ws(' ', 'Road', nullif(a->'extra'->>'road', ''))), 'Road'),
      nullif(trim(concat_ws(' ', 'Way', nullif(a->'extra'->>'way', ''))), 'Way'),
      nullif(trim(concat_ws(' ', 'Avenue', nullif(a->'extra'->>'avenue', ''))), 'Avenue'),
      nullif(trim(concat_ws(' ', 'Block', nullif(a->'extra'->>'block', ''))), 'Block'),
      nullif(trim(concat_ws(' ', 'Zone', nullif(a->'extra'->>'zone', ''))), 'Zone'),
      nullif(a->>'address1', '')),
    'address2', concat_ws(', ',
      nullif(a->'extra'->>'unit', ''),
      nullif(a->'extra'->>'district', ''),
      nullif(trim(concat_ws(' ', 'Additional no.', nullif(a->'extra'->>'additional_number', ''))), 'Additional no.'),
      nullif(trim(concat_ws(' ', 'Short address', nullif(a->'extra'->>'short_address', ''))), 'Short address'),
      nullif(trim(concat_ws(' ', 'Makani', nullif(a->'extra'->>'makani', ''))), 'Makani'),
      nullif(a->>'address2', '')),
    'extra', '{}'::jsonb)
  END
$$;
-- +goose StatementEnd

UPDATE orders SET shipping_address = pg_temp.fold_address(shipping_address), billing_address = pg_temp.fold_address(billing_address)
  WHERE shipping_address ? 'extra' OR billing_address ? 'extra';
UPDATE draft_orders SET shipping_address = pg_temp.fold_address(shipping_address), billing_address = pg_temp.fold_address(billing_address)
  WHERE shipping_address ? 'extra' OR billing_address ? 'extra';
UPDATE checkouts SET shipping_address = pg_temp.fold_address(shipping_address), billing_address = pg_temp.fold_address(billing_address)
  WHERE shipping_address ? 'extra' OR billing_address ? 'extra';
UPDATE locations SET address = pg_temp.fold_address(address) WHERE address ? 'extra';
UPDATE suppliers SET address = pg_temp.fold_address(address) WHERE address ? 'extra';
UPDATE store_settings SET address = pg_temp.fold_address(address) WHERE address ? 'extra';
UPDATE organizations SET address = pg_temp.fold_address(address) WHERE address ? 'extra';

-- Customer addresses keep the parts in columns.
UPDATE customer_addresses c SET address1 = left(f->>'address1', 255), address2 = left(f->>'address2', 255), extra = '{}'
  FROM (SELECT store_id, id, pg_temp.fold_address(jsonb_build_object('address1', address1, 'address2', address2, 'extra', extra)) AS f
        FROM customer_addresses WHERE extra <> '{}') x
  WHERE c.store_id = x.store_id AND c.id = x.id;

-- +goose Down
-- The folded parts can't be split again; nothing to undo.
SELECT 1;
