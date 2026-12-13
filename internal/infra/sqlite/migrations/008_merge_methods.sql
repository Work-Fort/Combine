-- +goose Up
ALTER TABLE repos ADD COLUMN allow_squash_merge BOOLEAN NOT NULL DEFAULT 0;
ALTER TABLE repos ADD COLUMN allow_merge_commit BOOLEAN NOT NULL DEFAULT 1;
ALTER TABLE repos ADD COLUMN allow_rebase_merge BOOLEAN NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE repos DROP COLUMN allow_rebase_merge;
ALTER TABLE repos DROP COLUMN allow_merge_commit;
ALTER TABLE repos DROP COLUMN allow_squash_merge;
