-- +goose Up
-- Who may merge into the main branch: a number of workfort.common.v1.MergePolicy.
-- 0 means that nobody ever set it, and the usual rights decide. The revision
-- counts the changes.
ALTER TABLE repos ADD COLUMN merge_ceiling INTEGER NOT NULL DEFAULT 0;
ALTER TABLE repos ADD COLUMN merge_ceiling_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE repos ADD COLUMN merge_ceiling_updated_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE repos DROP COLUMN merge_ceiling_updated_at;
ALTER TABLE repos DROP COLUMN merge_ceiling_revision;
ALTER TABLE repos DROP COLUMN merge_ceiling;
