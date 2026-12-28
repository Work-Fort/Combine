-- +goose Up
-- Builds that Combine started, and the verified receipts for the container images that
-- they published (workfort/combine/v1/build_receipt.proto). Rows are never changed. There
-- are no foreign keys to repos: this history outlives repositories, and no repository ID is used
-- twice. The times are in Unix milliseconds.
CREATE TABLE build_dispatches (
    repo_id           BIGINT NOT NULL,
    build_job_id      TEXT NOT NULL,
    output_key        TEXT NOT NULL,
    -- The proven identity of the Nexus that got the build. It is not an address.
    nexus_authority   TEXT NOT NULL,
    -- A JSON list of numbers.
    attempts          TEXT NOT NULL,
    commit_sha        TEXT NOT NULL,
    workflow_ref      TEXT NOT NULL,
    workflow_revision TEXT NOT NULL,
    builder_identity  TEXT NOT NULL,
    factory_id        TEXT NOT NULL,
    namespace_id      TEXT NOT NULL,
    image_repo_id     TEXT NOT NULL,
    created_at        BIGINT NOT NULL,
    PRIMARY KEY (repo_id, build_job_id, output_key)
);

CREATE TABLE build_receipts (
    id                TEXT PRIMARY KEY,
    repo_id           BIGINT NOT NULL,
    build_job_id      TEXT NOT NULL,
    attempt           INTEGER NOT NULL CHECK (attempt > 0),
    output_key        TEXT NOT NULL,
    commit_sha        TEXT NOT NULL,
    workflow_ref      TEXT NOT NULL,
    workflow_revision TEXT NOT NULL,
    builder_identity  TEXT NOT NULL,
    factory_id        TEXT NOT NULL,
    namespace_id      TEXT NOT NULL,
    image_repo_id     TEXT NOT NULL,
    digest            TEXT NOT NULL,
    media_type        TEXT NOT NULL,
    verified_at       BIGINT NOT NULL,
    UNIQUE (repo_id, build_job_id, attempt, output_key),
    FOREIGN KEY (repo_id, build_job_id, output_key) REFERENCES build_dispatches (repo_id, build_job_id, output_key)
);
CREATE INDEX build_receipts_list ON build_receipts (repo_id, verified_at DESC, id);

-- The answers to successful calls, by idempotency key.
CREATE TABLE build_receipt_calls (
    caller_id       TEXT NOT NULL,
    repo_id         BIGINT NOT NULL,
    idempotency_key TEXT NOT NULL,
    build_job_id    TEXT NOT NULL,
    attempt         INTEGER NOT NULL,
    output_key      TEXT NOT NULL,
    created         BOOLEAN NOT NULL,
    receipt_id      TEXT NOT NULL REFERENCES build_receipts (id),
    PRIMARY KEY (caller_id, repo_id, idempotency_key)
);

-- +goose Down
DROP TABLE build_receipt_calls;
DROP TABLE build_receipts;
DROP TABLE build_dispatches;
