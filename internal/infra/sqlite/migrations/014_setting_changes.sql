-- +goose Up
-- Audit trail of changes to the server settings. It has no foreign keys, so
-- records outlive the identities they name. old_value is empty if the setting
-- had no row. created_at is in Unix seconds; ids sort by time.
CREATE TABLE setting_changes (
    id          TEXT PRIMARY KEY,
    setting     TEXT NOT NULL,
    actor_id    TEXT NOT NULL,
    actor_name  TEXT NOT NULL,
    auth_method TEXT NOT NULL,
    old_value   TEXT NOT NULL,
    new_value   TEXT NOT NULL,
    created_at  BIGINT NOT NULL
);
CREATE INDEX setting_changes_created_at ON setting_changes (created_at);

-- +goose Down
DROP TABLE setting_changes;
