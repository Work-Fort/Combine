-- +goose Up
ALTER TABLE repos ADD COLUMN upstream_url TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN upstream_public_branches TEXT NOT NULL DEFAULT '[]';
ALTER TABLE repos ADD COLUMN upstream_public_tags TEXT NOT NULL DEFAULT '[]';
ALTER TABLE repos ADD COLUMN upstream_sync_mode TEXT NOT NULL DEFAULT 'off';
ALTER TABLE repos ADD COLUMN upstream_allow_trunk_push BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE repos ADD COLUMN upstream_last_sync_at TIMESTAMPTZ;
ALTER TABLE repos ADD COLUMN upstream_last_sync_status TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN upstream_last_sync_error TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE repos DROP COLUMN upstream_last_sync_error;
ALTER TABLE repos DROP COLUMN upstream_last_sync_status;
ALTER TABLE repos DROP COLUMN upstream_last_sync_at;
ALTER TABLE repos DROP COLUMN upstream_allow_trunk_push;
ALTER TABLE repos DROP COLUMN upstream_sync_mode;
ALTER TABLE repos DROP COLUMN upstream_public_tags;
ALTER TABLE repos DROP COLUMN upstream_public_branches;
ALTER TABLE repos DROP COLUMN upstream_url;
