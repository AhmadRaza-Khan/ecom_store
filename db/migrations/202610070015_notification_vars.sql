-- In-app notifications are rendered in the viewer's language when listed:
-- keep the template variables, not just text rendered in one language.

-- +goose Up
ALTER TABLE admin_notifications ADD COLUMN vars jsonb NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE admin_notifications DROP COLUMN vars;
