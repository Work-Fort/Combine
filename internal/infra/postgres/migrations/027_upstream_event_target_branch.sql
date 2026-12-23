-- +goose Up
-- The branch a pull request merges into. NULL on events stored before this column.
ALTER TABLE upstream_events ADD COLUMN target_branch TEXT;

-- +goose Down
ALTER TABLE upstream_events DROP COLUMN target_branch;
