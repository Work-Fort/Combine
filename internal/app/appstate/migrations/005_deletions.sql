-- +goose Up

-- Slots that their user deleted. A restored backup can bring a slot back, so
-- this is applied before anything is served. Rows never expire, and have no
-- user, label or content. The file "deletions" in the storage folder has the same.
CREATE TABLE app_state_deletions (
    slot_id    TEXT PRIMARY KEY,
    deleted_at BIGINT NOT NULL
);

-- +goose Down
DROP TABLE app_state_deletions;
