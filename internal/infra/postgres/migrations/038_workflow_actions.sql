-- +goose Up
-- The actions of work items on branches and pull requests
-- (workfort/combine/v1/workflow_action.proto). The times are in Unix milliseconds, and
-- 0 means not set.
CREATE TABLE workflow_actions (
    id              TEXT PRIMARY KEY,
    caller_id       TEXT NOT NULL,
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    -- The request and who sent it, as JSON without secrets.
    request         TEXT NOT NULL,
    caller          TEXT NOT NULL,
    -- There is no foreign key: what was done outlives the repository and the grant.
    repo_id         BIGINT NOT NULL,
    grant_id        TEXT NOT NULL,
    work_id         TEXT NOT NULL,
    state           TEXT NOT NULL CHECK (state IN ('pending', 'running', 'unknown', 'succeeded', 'failed')),
    error_code      INTEGER NOT NULL,
    error_message   TEXT NOT NULL,
    error_head      TEXT NOT NULL,
    retryable       BOOLEAN NOT NULL,
    -- When a write was sent whose outcome isn't known yet.
    sent_at         BIGINT NOT NULL,
    base_sha        TEXT NOT NULL,
    result          TEXT NOT NULL,
    created_at      BIGINT NOT NULL,
    updated_at      BIGINT NOT NULL,
    UNIQUE (caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key)
);
CREATE INDEX workflow_actions_state ON workflow_actions (state, created_at);

-- The commit that a review was about. Empty for older ones, which count for no commit.
ALTER TABLE pull_request_reviews ADD COLUMN head_sha TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE pull_request_reviews DROP COLUMN head_sha;
DROP TABLE workflow_actions;
