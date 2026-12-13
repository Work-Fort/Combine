-- +goose Up
ALTER TABLE repos ADD COLUMN allow_squash_merge BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE repos ADD COLUMN allow_merge_commit BOOLEAN NOT NULL DEFAULT TRUE;
ALTER TABLE repos ADD COLUMN allow_rebase_merge BOOLEAN NOT NULL DEFAULT TRUE;

-- +goose Down
ALTER TABLE repos DROP COLUMN allow_rebase_merge;
ALTER TABLE repos DROP COLUMN allow_merge_commit;
ALTER TABLE repos DROP COLUMN allow_squash_merge;
