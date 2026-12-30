-- +goose Up
-- Setup grants for newly created teams (workfort/common/v1/delegation_opt_in.proto).
-- They are apart from the policy: nothing here changes a permission in it, and the
-- policy changes nothing here. The times are in Unix milliseconds, 0 means not set, and
-- the lists are JSON.

-- The only row counts the changes of rules. Every writer locks it first.
CREATE TABLE setup_grant_state (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    revision BIGINT NOT NULL
);
INSERT INTO setup_grant_state (id, revision) VALUES (1, 0);

-- Without a row, an operation is off.
CREATE TABLE setup_grant_rules (
    service_principal TEXT NOT NULL,
    operation         TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('enabled', 'disabled', 'suspended')),
    -- Where Hive's team history was at the opt-in.
    directory_epoch   TEXT NOT NULL,
    opt_in_after_seq  BIGINT NOT NULL,
    cutoff_digest     TEXT NOT NULL,
    -- The newest point of the same history that was seen since then. It decides nothing.
    observed_seq      BIGINT NOT NULL,
    observed_digest   TEXT NOT NULL,
    suspension_reason TEXT NOT NULL,
    revision          BIGINT NOT NULL,
    -- Empty if Combine suspended the rule.
    updated_by        TEXT NOT NULL,
    updated_by_name   TEXT NOT NULL,
    updated_by_kind   TEXT NOT NULL,
    updated_at        BIGINT NOT NULL,
    PRIMARY KEY (service_principal, operation)
);

-- There is no foreign key: grants outlive rules, and a revoked one is never deleted, so
-- that nothing can issue it again.
CREATE TABLE setup_grants (
    service_principal TEXT NOT NULL,
    operation         TEXT NOT NULL,
    team_id           TEXT NOT NULL,
    state             TEXT NOT NULL CHECK (state IN ('active', 'revoked')),
    rule_revision     BIGINT NOT NULL,
    issued_at         BIGINT NOT NULL,
    revoked_at        BIGINT NOT NULL,
    revoked_by        TEXT NOT NULL,
    revoked_by_name   TEXT NOT NULL,
    revoked_by_kind   TEXT NOT NULL,
    PRIMARY KEY (service_principal, operation, team_id)
);

-- The answers to changes of rules, by idempotency key.
CREATE TABLE setup_grant_calls (
    admin_id        TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    response        TEXT NOT NULL,
    created_at      BIGINT NOT NULL,
    PRIMARY KEY (admin_id, idempotency_key)
);

-- Who changed what, and why.
CREATE TABLE setup_grant_events (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at                BIGINT NOT NULL,
    actor             TEXT NOT NULL,
    actor_name        TEXT NOT NULL,
    actor_kind        TEXT NOT NULL,
    action            TEXT NOT NULL,
    service_principal TEXT NOT NULL,
    operations        TEXT NOT NULL,
    team_ids          TEXT NOT NULL,
    note              TEXT NOT NULL,
    detail            TEXT NOT NULL,
    revision          BIGINT NOT NULL
);

-- +goose Down
DROP TABLE setup_grant_events;
DROP TABLE setup_grant_calls;
DROP TABLE setup_grants;
DROP TABLE setup_grant_rules;
DROP TABLE setup_grant_state;
