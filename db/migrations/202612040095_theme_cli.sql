-- The sooquna CLI (specs-v2/47): each computer a user signs in on, so they
-- can see and sign out their CLI sessions.

-- +goose Up
CREATE TABLE cli_devices (
  user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  id           uuid NOT NULL,
  name         text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
  session_id   uuid NOT NULL,           -- the OAuth session its tokens belong to
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_used_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, id)
);
CREATE UNIQUE INDEX cli_devices_session_idx ON cli_devices (user_id, session_id);

-- +goose Down
DROP TABLE cli_devices;
