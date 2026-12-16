-- +goose Up
-- Desired forge settings of a repository. Every change is a new immutable
-- revision; the newest is in force. created_at is Unix seconds.
CREATE TABLE forge_desired_revisions (
    repo_id       INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    revision      BIGINT NOT NULL,
    settings_json TEXT NOT NULL,
    created_by    TEXT NOT NULL,
    note          TEXT NOT NULL DEFAULT '',
    created_at    BIGINT NOT NULL,
    PRIMARY KEY (repo_id, revision)
);

-- +goose Down
DROP TABLE forge_desired_revisions;
