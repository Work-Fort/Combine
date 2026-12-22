-- +goose Up

-- Contents by SHA-256, per user. A row is saved before its file is stored, so
-- that a file without a row cannot be left behind.
CREATE TABLE app_state_objects (
    user_id TEXT NOT NULL,
    sha256  TEXT NOT NULL,
    PRIMARY KEY (user_id, sha256)
);

CREATE TABLE app_state_snapshots (
    id            TEXT PRIMARY KEY,
    slot_id       TEXT NOT NULL REFERENCES app_state_slots (id) ON DELETE CASCADE,
    revision      BIGINT NOT NULL,
    base_revision BIGINT NOT NULL,
    created_at    BIGINT NOT NULL
);
CREATE UNIQUE INDEX app_state_snapshots_by_revision ON app_state_snapshots (slot_id, revision);

CREATE TABLE app_state_snapshot_files (
    snapshot_id TEXT NOT NULL REFERENCES app_state_snapshots (id) ON DELETE CASCADE,
    path        TEXT NOT NULL,
    user_id     TEXT NOT NULL,
    sha256      TEXT NOT NULL,
    size        BIGINT NOT NULL,
    PRIMARY KEY (snapshot_id, path),
    FOREIGN KEY (user_id, sha256) REFERENCES app_state_objects (user_id, sha256)
);
CREATE INDEX app_state_snapshot_files_by_content ON app_state_snapshot_files (user_id, sha256);

-- A write in progress, or the result of a finished one for its retries.
CREATE TABLE app_state_writes (
    id                TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL,
    slot_id           TEXT NOT NULL REFERENCES app_state_slots (id) ON DELETE CASCADE,
    idempotency_key   TEXT NOT NULL,
    -- SHA-256 of what was asked for, to notice another request with the same key.
    fingerprint       TEXT NOT NULL,
    expected_revision BIGINT NOT NULL,
    -- open, complete or stale
    state             TEXT NOT NULL,
    -- The new snapshot when the state is complete.
    snapshot_id       TEXT NOT NULL,
    expires_at        BIGINT NOT NULL
);
CREATE UNIQUE INDEX app_state_writes_by_key ON app_state_writes (user_id, idempotency_key);
CREATE INDEX app_state_writes_by_slot ON app_state_writes (slot_id);
CREATE INDEX app_state_writes_by_expiry ON app_state_writes (expires_at);

-- The files of open writes.
CREATE TABLE app_state_write_files (
    write_id TEXT NOT NULL REFERENCES app_state_writes (id) ON DELETE CASCADE,
    path     TEXT NOT NULL,
    user_id  TEXT NOT NULL,
    sha256   TEXT NOT NULL,
    size     BIGINT NOT NULL,
    -- 1 once the content was sent for this write, or if the slot had it.
    present  INTEGER NOT NULL,
    PRIMARY KEY (write_id, path),
    FOREIGN KEY (user_id, sha256) REFERENCES app_state_objects (user_id, sha256)
);
CREATE INDEX app_state_write_files_by_content ON app_state_write_files (user_id, sha256);

-- +goose Down
DROP TABLE app_state_write_files;
DROP TABLE app_state_writes;
DROP TABLE app_state_snapshot_files;
DROP TABLE app_state_snapshots;
DROP TABLE app_state_objects;
