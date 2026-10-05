-- Database roles (see specs 02_multitenancy §2).
-- LOCAL DEV AND TESTS ONLY: passwords here are not secrets. Production roles are
-- provisioned by Terraform with generated credentials.
--
-- ecom_owner     owns the schema, runs migrations (CI only). Never used by apps.
-- ecom_app       api/storefront/worker. RLS enforced.
-- ecom_platform  global tables and cross-store jobs. Separate pool, every use audited.
-- ecom_readonly  analytics/support read access. RLS enforced.
CREATE ROLE ecom_owner    LOGIN PASSWORD 'ecom_owner'    BYPASSRLS;
CREATE ROLE ecom_app      LOGIN PASSWORD 'ecom_app'      NOBYPASSRLS;
CREATE ROLE ecom_platform LOGIN PASSWORD 'ecom_platform' BYPASSRLS;
CREATE ROLE ecom_readonly LOGIN PASSWORD 'ecom_readonly' NOBYPASSRLS;
