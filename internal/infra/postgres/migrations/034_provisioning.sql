-- +goose Up
-- The idempotency keys of calls that change something on behalf of a person or
-- an agent (workfort/common/v1/provisioning.proto), with the original result. A
-- row without a result is a reserved key: its call still runs, or was cut off.
-- There are no foreign keys, because a result outlives what it names. The times
-- are in Unix milliseconds.
CREATE TABLE provisioning_operations (
    id              TEXT PRIMARY KEY,
    caller_id       TEXT NOT NULL,
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    done            BOOLEAN NOT NULL DEFAULT FALSE,
    status          INTEGER NOT NULL DEFAULT 0,
    -- The ID of the repository or webhook, and its revision from the creation.
    resource_id     TEXT NOT NULL,
    revision        BIGINT NOT NULL DEFAULT 0,
    -- The repository it is about, and its Hive project.
    repo_name       TEXT NOT NULL,
    project_id      TEXT NOT NULL,
    result          TEXT NOT NULL DEFAULT '',
    created_at      BIGINT NOT NULL,
    done_at         BIGINT NOT NULL DEFAULT 0,
    UNIQUE (caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key)
);
CREATE INDEX provisioning_operations_resource ON provisioning_operations (operation, resource_id);

-- revision counts the changes to the settings. used says that somebody used the
-- repository, and is never reset. Everything that isn't created on behalf of a
-- person counts as used, and so does everything from before this migration.
ALTER TABLE repos ADD COLUMN revision BIGINT NOT NULL DEFAULT 1;
ALTER TABLE repos ADD COLUMN used BOOLEAN NOT NULL DEFAULT TRUE;
-- The person that a service created the repository for, and the run.
ALTER TABLE repos ADD COLUMN creator_issuer TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN creator_subject TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN provisioning_run TEXT NOT NULL DEFAULT '';
-- The one push with which the creator started the repository.
ALTER TABLE repos ADD COLUMN first_push_ref TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN first_push_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE repos ADD COLUMN first_push_done BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE webhooks ADD COLUMN revision BIGINT NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE webhooks DROP COLUMN revision;
ALTER TABLE repos DROP COLUMN first_push_done;
ALTER TABLE repos DROP COLUMN first_push_sha;
ALTER TABLE repos DROP COLUMN first_push_ref;
ALTER TABLE repos DROP COLUMN provisioning_run;
ALTER TABLE repos DROP COLUMN creator_subject;
ALTER TABLE repos DROP COLUMN creator_issuer;
ALTER TABLE repos DROP COLUMN used;
ALTER TABLE repos DROP COLUMN revision;
DROP TABLE provisioning_operations;
