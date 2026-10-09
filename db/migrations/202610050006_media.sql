-- Files & media (specs 24): assets, direct-to-storage uploads, where-used
-- references, and per-store storage usage.

-- +goose Up
CREATE TYPE asset_kind AS ENUM ('image', 'video', 'file', 'model3d');
CREATE TYPE asset_status AS ENUM ('uploading', 'processing', 'ready', 'failed');
CREATE TYPE upload_status AS ENUM ('pending', 'completed', 'expired');

CREATE TABLE assets (
  store_id         uuid NOT NULL REFERENCES stores (id),
  id               uuid NOT NULL,
  kind             asset_kind NOT NULL,
  purpose          text NOT NULL,
  filename         text NOT NULL CHECK (length(filename) BETWEEN 1 AND 255),
  content_type     text NOT NULL,
  size_bytes       bigint NOT NULL CHECK (size_bytes >= 0),
  width            integer,
  height           integer,
  duration_ms      integer,
  alt              text NOT NULL DEFAULT '' CHECK (length(alt) <= 512),
  alt_translations jsonb NOT NULL DEFAULT '{}',
  focal_x          real CHECK (focal_x BETWEEN 0 AND 1),
  focal_y          real CHECK (focal_y BETWEEN 0 AND 1),
  dominant_color   text,
  blurhash         text,
  public           boolean NOT NULL,       -- sooquna-assets (CDN) vs sooquna-private (signed URLs)
  staging_key      text,                   -- private upload object, removed after processing
  storage_key      text,                   -- processed original
  variants         jsonb NOT NULL DEFAULT '[]', -- [{"width":640,"format":"webp","key":"...","size":123}]
  status           asset_status NOT NULL,
  error            text,
  checksum_sha256  text,
  created_by       uuid,
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  deleted_at       timestamptz,
  version          integer NOT NULL DEFAULT 1,
  PRIMARY KEY (store_id, id)
);
CREATE INDEX assets_library_idx ON assets (store_id, created_at DESC, id DESC) WHERE deleted_at IS NULL;
CREATE INDEX assets_kind_idx ON assets (store_id, kind, created_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX assets_purge_idx ON assets (deleted_at) WHERE deleted_at IS NOT NULL;
CREATE TRIGGER assets_set_updated_at BEFORE UPDATE ON assets FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE uploads (
  store_id     uuid NOT NULL REFERENCES stores (id),
  id           uuid NOT NULL,
  purpose      text NOT NULL,
  filename     text NOT NULL,
  content_type text NOT NULL,
  size_bytes   bigint NOT NULL CHECK (size_bytes > 0),
  storage_key  text NOT NULL,
  status       upload_status NOT NULL DEFAULT 'pending',
  asset_id     uuid,              -- set on completion
  replaces_id  uuid,              -- "replace file" keeps the asset id
  created_by   uuid,
  expires_at   timestamptz NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (store_id, id)
);
CREATE INDEX uploads_expired_idx ON uploads (expires_at) WHERE status = 'pending';

CREATE TABLE asset_references (
  store_id uuid NOT NULL,
  asset_id uuid NOT NULL,
  ref_type text NOT NULL,   -- product, collection, page, theme_section, ...
  ref_id   text NOT NULL,
  field    text NOT NULL DEFAULT '',
  PRIMARY KEY (store_id, asset_id, ref_type, ref_id, field),
  FOREIGN KEY (store_id, asset_id) REFERENCES assets (store_id, id) ON DELETE CASCADE
);

CREATE TABLE storage_usage (
  store_id   uuid PRIMARY KEY REFERENCES stores (id),
  bytes_used bigint NOT NULL DEFAULT 0,
  updated_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE assets ENABLE ROW LEVEL SECURITY;
ALTER TABLE assets FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON assets
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE uploads ENABLE ROW LEVEL SECURITY;
ALTER TABLE uploads FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON uploads
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE asset_references ENABLE ROW LEVEL SECURITY;
ALTER TABLE asset_references FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON asset_references
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);
ALTER TABLE storage_usage ENABLE ROW LEVEL SECURITY;
ALTER TABLE storage_usage FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON storage_usage
  USING (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid)
  WITH CHECK (store_id = NULLIF(current_setting('app.store_id', true), '')::uuid);

-- +goose Down
DROP TABLE storage_usage;
DROP TABLE asset_references;
DROP TABLE uploads;
DROP TABLE assets;
DROP TYPE upload_status;
DROP TYPE asset_status;
DROP TYPE asset_kind;
