-- +goose Up
-- Copy of Hive's shared permission bundles and central assignments. It is one
-- row, so readers in other processes (git hooks) always see a whole snapshot.
-- Times are Unix seconds, 0 for never.
CREATE TABLE policy_bundles (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    data            TEXT NOT NULL,
    checked_at      BIGINT NOT NULL,
    last_attempt_at BIGINT NOT NULL,
    last_error      TEXT NOT NULL
);
INSERT INTO policy_bundles (id, data, checked_at, last_attempt_at, last_error) VALUES (1, '', 0, 0, '');

-- +goose Down
DROP TABLE policy_bundles;
