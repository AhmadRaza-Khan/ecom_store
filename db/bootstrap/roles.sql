-- Database roles (see specs 02_multitenancy §2).
-- LOCAL DEV AND TESTS ONLY: passwords here are not secrets. Production roles are
-- provisioned by Terraform with generated credentials.
--
-- sooquna_owner     owns the schema, runs migrations (CI only). Never used by apps.
-- sooquna_app       api/storefront/worker. RLS enforced.
-- sooquna_platform  global tables and cross-store jobs. Separate pool, every use audited.
-- sooquna_readonly  analytics/support read access. RLS enforced.
CREATE ROLE sooquna_owner    LOGIN PASSWORD 'sooquna_owner'    BYPASSRLS;
CREATE ROLE sooquna_app      LOGIN PASSWORD 'sooquna_app'      NOBYPASSRLS;
CREATE ROLE sooquna_platform LOGIN PASSWORD 'sooquna_platform' BYPASSRLS;
CREATE ROLE sooquna_readonly LOGIN PASSWORD 'sooquna_readonly' NOBYPASSRLS;
