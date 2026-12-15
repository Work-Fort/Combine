-- +goose Up
-- Audit trail of super admin changes and refused policy changes. Like
-- force_publish_audit, it has no foreign keys, so records outlive the
-- identities they name. created_at is in Unix seconds.
CREATE TABLE super_admin_audit (
    id              TEXT PRIMARY KEY,
    actor_id        TEXT NOT NULL,
    actor_name      TEXT NOT NULL,
    auth_method     TEXT NOT NULL,
    action          TEXT NOT NULL,
    result          TEXT NOT NULL,
    detail          TEXT NOT NULL,
    policy_revision BIGINT NOT NULL,
    created_at      BIGINT NOT NULL
);
CREATE INDEX super_admin_audit_created_at ON super_admin_audit (created_at);

-- +goose Down
DROP TABLE super_admin_audit;
