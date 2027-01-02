-- +goose Up
-- Repositories whose Git objects are in object storage: their refs, and which packs they
-- have. There are no Git objects here and no row for each of them. There are no foreign
-- keys to repos: the state outlives a repository, to refuse late pushes and to delete its
-- files, and no repository ID is used twice. The times are in Unix milliseconds.
CREATE TABLE git_repo_state (
    repo_id          BIGINT PRIMARY KEY,
    generation       BIGINT NOT NULL,
    manifest_version BIGINT NOT NULL,
    head_target      TEXT NOT NULL,
    -- 0 unless it was deleted.
    deleted_at       BIGINT NOT NULL DEFAULT 0,
    updated_at       BIGINT NOT NULL
);

CREATE TABLE git_refs (
    repo_id    BIGINT NOT NULL,
    -- Git orders refs by their bytes.
    name       TEXT COLLATE "C" NOT NULL,
    oid        TEXT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (repo_id, name)
);

CREATE TABLE git_packs (
    repo_id          BIGINT NOT NULL,
    generation       BIGINT NOT NULL,
    pack_id          TEXT NOT NULL,
    pack_key         TEXT NOT NULL UNIQUE,
    idx_key          TEXT NOT NULL UNIQUE,
    size_bytes       BIGINT NOT NULL,
    object_count     BIGINT NOT NULL,
    state            TEXT NOT NULL CHECK (state IN ('live', 'retired')),
    manifest_version BIGINT NOT NULL,
    created_at       BIGINT NOT NULL,
    PRIMARY KEY (repo_id, generation, pack_id)
);

-- Pushes that aren't cleaned up yet. staging_keys_json is a JSON list.
CREATE TABLE git_pending_pushes (
    push_id           TEXT PRIMARY KEY,
    repo_id           BIGINT NOT NULL,
    generation        BIGINT NOT NULL,
    reservation_id    TEXT NOT NULL,
    staging_keys_json TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('staging', 'publishing', 'committed', 'aborted')),
    created_at        BIGINT NOT NULL,
    updated_at        BIGINT NOT NULL
);
CREATE INDEX git_pending_pushes_age ON git_pending_pushes (updated_at, push_id);

-- Objects that still have to be deleted from object storage.
CREATE TABLE object_deletions (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    storage_key TEXT NOT NULL UNIQUE,
    repo_id     BIGINT NOT NULL,
    attempts    INTEGER NOT NULL DEFAULT 0,
    last_error  TEXT NOT NULL DEFAULT '',
    created_at  BIGINT NOT NULL
);
CREATE INDEX object_deletions_next ON object_deletions (attempts, id);

-- +goose Down
DROP TABLE object_deletions;
DROP TABLE git_pending_pushes;
DROP TABLE git_packs;
DROP TABLE git_refs;
DROP TABLE git_repo_state;
