-- +goose Up
-- Imports into new repositories that run in the background on behalf of a person
-- (workfort/combine/v1/repo_provisioning.proto). The id is the one of the operation
-- in provisioning_operations that started the import. The times are in Unix
-- milliseconds, and 0 means not yet.
CREATE TABLE repo_imports (
    id              TEXT PRIMARY KEY,
    caller_id       TEXT NOT NULL,
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    plan_id         TEXT NOT NULL,
    run_id          TEXT NOT NULL,
    step_id         TEXT NOT NULL,
    -- What the policy needs to know of the service, in JSON. No credential.
    caller          TEXT NOT NULL,
    -- The forge of the source, or empty, and the address that is read.
    provider        TEXT NOT NULL,
    source_url      TEXT NOT NULL,
    default_branch  TEXT NOT NULL,
    repo_name       TEXT NOT NULL,
    description     TEXT NOT NULL,
    project_id      TEXT NOT NULL,
    merge_ceiling   INTEGER NOT NULL,
    audience        INTEGER NOT NULL,
    audience_digest TEXT NOT NULL,
    run             TEXT NOT NULL,
    state           TEXT NOT NULL,
    phase           TEXT NOT NULL DEFAULT '',
    received_bytes  BIGINT NOT NULL DEFAULT 0,
    error_code      INTEGER NOT NULL DEFAULT 0,
    error_message   TEXT NOT NULL DEFAULT '',
    -- There is no foreign key: the import outlives the repository.
    repo_id         BIGINT NOT NULL DEFAULT 0,
    revision        BIGINT NOT NULL DEFAULT 0,
    -- The worker that has the import, and until when.
    worker          TEXT NOT NULL DEFAULT '',
    lease_until     BIGINT NOT NULL DEFAULT 0,
    created_at      BIGINT NOT NULL,
    updated_at      BIGINT NOT NULL,
    fetched_at      BIGINT NOT NULL DEFAULT 0,
    staged_until    BIGINT NOT NULL DEFAULT 0,
    disposed_at     BIGINT NOT NULL DEFAULT 0
);
-- A step has one import, until that ended without a repository and its staged
-- content is gone.
CREATE UNIQUE INDEX repo_imports_step ON repo_imports (caller_id, actor_issuer, actor_subject, team_id, run_id, step_id) WHERE disposed_at = 0;
CREATE INDEX repo_imports_state ON repo_imports (state);

-- +goose Down
DROP TABLE repo_imports;
