-- +goose Up
-- The revision whose content a rollback restored, 0 for other changes.
ALTER TABLE policy_revisions ADD COLUMN rolled_back_from BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE policy_revisions DROP COLUMN rolled_back_from;
