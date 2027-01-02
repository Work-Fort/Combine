-- +goose Up
-- What a repository on disk keeps in its own files: when it was last changed, in Unix
-- milliseconds or 0, and the LFS endpoint of a mirror.
ALTER TABLE git_repo_state ADD COLUMN last_modified INTEGER NOT NULL DEFAULT 0;
ALTER TABLE git_repo_state ADD COLUMN lfs_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE git_repo_state DROP COLUMN lfs_url;
ALTER TABLE git_repo_state DROP COLUMN last_modified;
