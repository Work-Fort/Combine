-- +goose Up
-- Exact revisions that this Fort offers to others, and the ones it imported from them
-- (workfort/combine/v1/revision_transfer.proto). There are no foreign keys to repos: the
-- history outlives repositories, and no repository ID is used twice. The times are in Unix
-- milliseconds, and commits is a JSON list.
CREATE TABLE revision_offers (
    id                 TEXT PRIMARY KEY,
    repo_id            BIGINT NOT NULL,
    source_fort_id     TEXT NOT NULL,
    source_repo_id     TEXT NOT NULL,
    target_fort_id     TEXT NOT NULL,
    target_repo_id     TEXT NOT NULL,
    peer_principal     TEXT NOT NULL,
    base_sha           TEXT NOT NULL,
    head_sha           TEXT NOT NULL,
    head_tree          TEXT NOT NULL,
    commits            TEXT NOT NULL,
    bundle_sha256      TEXT NOT NULL,
    bundle_size        BIGINT NOT NULL,
    decompressed_bytes BIGINT NOT NULL,
    object_count       INTEGER NOT NULL,
    idempotency_key    TEXT NOT NULL,
    created_at         BIGINT NOT NULL,
    expires_at         BIGINT NOT NULL,
    -- 0 unless it was revoked. Nothing else here ever changes.
    revoked_at         BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE revision_imports (
    id                 TEXT PRIMARY KEY,
    repo_id            BIGINT NOT NULL,
    offer_id           TEXT NOT NULL,
    source_fort_id     TEXT NOT NULL,
    source_repo_id     TEXT NOT NULL,
    target_fort_id     TEXT NOT NULL,
    target_repo_id     TEXT NOT NULL,
    peer_principal     TEXT NOT NULL,
    base_sha           TEXT NOT NULL,
    head_sha           TEXT NOT NULL,
    head_tree          TEXT NOT NULL,
    commits            TEXT NOT NULL,
    bundle_sha256      TEXT NOT NULL,
    bundle_size        BIGINT NOT NULL,
    decompressed_bytes BIGINT NOT NULL,
    object_count       INTEGER NOT NULL,
    imported_at        BIGINT NOT NULL,
    promoted           BOOLEAN NOT NULL DEFAULT FALSE,
    -- Set before the branch is created, so that a promotion that was cut off is known.
    promoted_branch    TEXT NOT NULL DEFAULT '',
    promoted_by        TEXT NOT NULL DEFAULT '',
    promoted_at        BIGINT NOT NULL DEFAULT 0,
    UNIQUE (repo_id, source_fort_id, source_repo_id, peer_principal, base_sha, head_sha),
    UNIQUE (repo_id, source_fort_id, offer_id)
);
CREATE INDEX revision_imports_list ON revision_imports (repo_id, imported_at DESC, id);

-- The answers to successful calls, by idempotency key.
CREATE TABLE revision_transfer_calls (
    kind            TEXT NOT NULL,
    caller_id       TEXT NOT NULL,
    repo_id         BIGINT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request         TEXT NOT NULL,
    result_id       TEXT NOT NULL,
    PRIMARY KEY (kind, caller_id, repo_id, idempotency_key)
);

-- +goose Down
DROP TABLE revision_transfer_calls;
DROP TABLE revision_imports;
DROP TABLE revision_offers;
