-- +goose Up
-- Tokens that people gave for a forge, encrypted with a key that is not in the
-- database. Times are Unix milliseconds, 0 for none; lists are JSON arrays.
CREATE TABLE forge_credentials (
    id           TEXT PRIMARY KEY,
    owner_issuer TEXT NOT NULL,
    owner_subject TEXT NOT NULL,
    provider     TEXT NOT NULL,
    purpose      TEXT NOT NULL CHECK (purpose IN ('import', 'grant')),
    key_version  INTEGER NOT NULL,
    nonce        BLOB,
    ciphertext   BLOB,
    state        TEXT NOT NULL CHECK (state IN ('reserved', 'active', 'ended')),
    actions      TEXT NOT NULL,
    repositories TEXT NOT NULL,
    revision     INTEGER NOT NULL,
    operation    TEXT NOT NULL,
    blocked      TEXT NOT NULL,
    expires_at   INTEGER NOT NULL,
    created_at   INTEGER NOT NULL,
    ended_at     INTEGER NOT NULL,
    ended_reason TEXT NOT NULL,
    CHECK (state <> 'ended' OR ciphertext IS NULL),
    CHECK (state <> 'reserved' OR expires_at > 0)
);
CREATE INDEX forge_credentials_owner ON forge_credentials (owner_issuer, owner_subject);
CREATE INDEX forge_credentials_state ON forge_credentials (state);

-- Each queued, running and finished use of a credential.
CREATE TABLE forge_credential_work (
    id            TEXT PRIMARY KEY,
    credential_id TEXT NOT NULL REFERENCES forge_credentials (id) ON DELETE CASCADE,
    action        TEXT NOT NULL,
    repository    TEXT NOT NULL,
    revision      INTEGER NOT NULL,
    state         TEXT NOT NULL CHECK (state IN ('queued', 'running', 'done', 'cancelled')),
    session       TEXT NOT NULL,
    reason        TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);
CREATE INDEX forge_credential_work_open ON forge_credential_work (credential_id, state);

-- One row: the generation and last change that the freshness mark must have too,
-- and the active key with a value to check it.
CREATE TABLE forge_credential_state (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    generation       INTEGER NOT NULL,
    change_id        TEXT NOT NULL,
    active_key       INTEGER NOT NULL,
    check_key        INTEGER NOT NULL,
    check_nonce      BLOB,
    check_ciphertext BLOB
);
INSERT INTO forge_credential_state (id, generation, change_id, active_key, check_key) VALUES (1, 0, '', 0, 0);

-- Running servers and the key versions they have.
CREATE TABLE forge_credential_replicas (
    id           TEXT PRIMARY KEY,
    session      TEXT NOT NULL,
    key_versions TEXT NOT NULL,
    seen_at      INTEGER NOT NULL
);

-- +goose Down
DROP TABLE forge_credential_replicas;
DROP TABLE forge_credential_state;
DROP TABLE forge_credential_work;
DROP TABLE forge_credentials;
