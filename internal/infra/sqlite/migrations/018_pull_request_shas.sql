-- +goose Up
-- Commits of the target and source branches when a pull request was merged
-- or closed, so its diff outlives the branches.
ALTER TABLE pull_requests ADD COLUMN base_sha TEXT;
ALTER TABLE pull_requests ADD COLUMN head_sha TEXT;

-- +goose Down
ALTER TABLE pull_requests DROP COLUMN head_sha;
ALTER TABLE pull_requests DROP COLUMN base_sha;
