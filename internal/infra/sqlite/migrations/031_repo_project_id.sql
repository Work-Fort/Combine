-- +goose Up
-- The Hive project that a repository belongs to, by ID. Empty means none. Rules
-- for "self" give access to the team that owns the project. project_name is only
-- a label and never fills this in.
ALTER TABLE repos ADD COLUMN project_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE repos DROP COLUMN project_id;
