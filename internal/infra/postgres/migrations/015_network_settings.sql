-- +goose Up
-- Proxy and extra certificates for connections to upstreams. At most one row,
-- which is missing until an administrator saves the settings. The proxy URLs may
-- hold passwords, so nothing else may copy the values.
CREATE TABLE network_settings (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    http_proxy  TEXT NOT NULL,
    https_proxy TEXT NOT NULL,
    no_proxy    TEXT NOT NULL,
    ca_bundle   TEXT NOT NULL
);

-- Who changed the row above and when, never the values. Like setting_changes, it
-- has no foreign keys, and created_at is in Unix seconds; ids sort by time.
CREATE TABLE network_setting_changes (
    id          TEXT PRIMARY KEY,
    actor_id    TEXT NOT NULL,
    actor_name  TEXT NOT NULL,
    auth_method TEXT NOT NULL,
    created_at  BIGINT NOT NULL
);

-- +goose Down
DROP TABLE network_setting_changes;
DROP TABLE network_settings;
