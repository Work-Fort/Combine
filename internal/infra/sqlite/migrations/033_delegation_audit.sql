-- +goose Up
-- Calls that a service made on behalf of a person or an agent, with both
-- identities. Like super_admin_audit, it has no foreign keys, so records outlive
-- what they name. created_at is in Unix seconds.
CREATE TABLE delegation_audit (
    id                 TEXT PRIMARY KEY,
    caller_id          TEXT NOT NULL,
    caller_auth_method TEXT NOT NULL,
    actor_issuer       TEXT NOT NULL,
    actor_subject      TEXT NOT NULL,
    actor_kind         TEXT NOT NULL,
    operation          TEXT NOT NULL,
    team_id            TEXT NOT NULL,
    project_id         TEXT NOT NULL,
    target             TEXT NOT NULL,
    plan_id            TEXT NOT NULL,
    run_id             TEXT NOT NULL,
    step_id            TEXT NOT NULL,
    instance_id        TEXT NOT NULL,
    work_item_id       TEXT NOT NULL,
    action_id          TEXT NOT NULL,
    policy_revision    BIGINT NOT NULL,
    result             TEXT NOT NULL,
    detail             TEXT NOT NULL,
    created_at         BIGINT NOT NULL
);
CREATE INDEX delegation_audit_created_at ON delegation_audit (created_at);

-- +goose Down
DROP TABLE delegation_audit;
