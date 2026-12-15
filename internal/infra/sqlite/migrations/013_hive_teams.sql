-- +goose Up
INSERT INTO settings (key, value) VALUES ('hive_sync_interval', '30s') ON CONFLICT (key) DO NOTHING;
INSERT INTO settings (key, value) VALUES ('hive_team_stale_after', '24h') ON CONFLICT (key) DO NOTHING;

-- Copy of Hive's team directory. It is one row, so readers in other processes
-- (git hooks) always see a whole snapshot. Times are Unix seconds, 0 for never.
CREATE TABLE team_directory (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    etag            TEXT NOT NULL,
    teams           TEXT NOT NULL,
    checked_at      BIGINT NOT NULL,
    last_attempt_at BIGINT NOT NULL,
    last_error      TEXT NOT NULL
);
INSERT INTO team_directory (id, etag, teams, checked_at, last_attempt_at, last_error) VALUES (1, '', '[]', 0, 0, '');

-- The verified principal that created each credential, for matching team
-- members. Identity records cannot tell: an agent whose certificate carries a
-- person's username shares that person's record. Empty for older credentials,
-- which therefore get no team grants.
ALTER TABLE api_keys ADD COLUMN principal_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE api_keys ADD COLUMN principal_id TEXT NOT NULL DEFAULT '';
ALTER TABLE identity_public_keys ADD COLUMN principal_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE identity_public_keys ADD COLUMN principal_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE identity_public_keys DROP COLUMN principal_id;
ALTER TABLE identity_public_keys DROP COLUMN principal_kind;
ALTER TABLE api_keys DROP COLUMN principal_id;
ALTER TABLE api_keys DROP COLUMN principal_kind;
DROP TABLE team_directory;
DELETE FROM settings WHERE key IN ('hive_sync_interval', 'hive_team_stale_after');
