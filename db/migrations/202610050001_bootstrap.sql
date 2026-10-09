-- Baseline shared by every module: extensions, updated_at trigger, and default
-- privileges so tables created by sooquna_owner are usable by the app roles.

-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;

-- +goose StatementBegin
CREATE FUNCTION set_updated_at() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at := now();
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO sooquna_app, sooquna_platform, sooquna_readonly;

ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sooquna_app, sooquna_platform;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  GRANT SELECT ON TABLES TO sooquna_readonly;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO sooquna_app, sooquna_platform;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  GRANT EXECUTE ON FUNCTIONS TO sooquna_app, sooquna_platform;

-- +goose Down
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  REVOKE EXECUTE ON FUNCTIONS FROM sooquna_app, sooquna_platform;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  REVOKE USAGE, SELECT ON SEQUENCES FROM sooquna_app, sooquna_platform;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  REVOKE SELECT ON TABLES FROM sooquna_readonly;
ALTER DEFAULT PRIVILEGES FOR ROLE sooquna_owner IN SCHEMA public
  REVOKE SELECT, INSERT, UPDATE, DELETE ON TABLES FROM sooquna_app, sooquna_platform;
REVOKE USAGE ON SCHEMA public FROM sooquna_app, sooquna_platform, sooquna_readonly;
DROP FUNCTION set_updated_at();
DROP EXTENSION IF EXISTS citext;
