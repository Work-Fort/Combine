-- Runs on SQLite and PostgreSQL. Every table of this module starts with
-- app_state_, and none refers to a table of Combine. Times are Unix microseconds.

-- +goose Up
CREATE TABLE app_state_slots (
    id               TEXT PRIMARY KEY,
    user_id          TEXT NOT NULL,
    project_id       TEXT NOT NULL,
    app_id           TEXT NOT NULL,
    bundle_digest    TEXT NOT NULL,
    label            TEXT NOT NULL,
    -- The label in lower case, for searching. SQLite's lower() is ASCII only.
    label_fold       TEXT NOT NULL,
    current_revision BIGINT NOT NULL DEFAULT 0,
    created_at       BIGINT NOT NULL,
    updated_at       BIGINT NOT NULL
);
CREATE INDEX app_state_slots_by_user ON app_state_slots (user_id, updated_at, id);
CREATE INDEX app_state_slots_by_app ON app_state_slots (user_id, project_id, app_id, updated_at, id);

-- +goose Down
DROP TABLE app_state_slots;
