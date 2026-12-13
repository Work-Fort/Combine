-- +goose Up
CREATE TABLE policy_revisions (
    revision    BIGINT PRIMARY KEY,
    policy_json TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    created_by  TEXT NOT NULL,
    note        TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- +goose Down
DROP TABLE policy_revisions;
