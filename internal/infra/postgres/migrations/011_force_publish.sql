-- +goose Up
ALTER TABLE repos ADD COLUMN upstream_allow_trunk_force_push BOOLEAN NOT NULL DEFAULT FALSE;

-- Audit trail of force-publishes to an upstream. It deliberately has no foreign
-- keys, so records outlive the repository and the identity they name.
-- Times are Unix seconds; finished_at is 0 until the push has an outcome.
CREATE TABLE force_publish_audit (
    id              TEXT PRIMARY KEY,
    actor_id        TEXT NOT NULL,
    actor_name      TEXT NOT NULL,
    repo            TEXT NOT NULL,
    upstream_url    TEXT NOT NULL,
    branch          TEXT NOT NULL,
    upstream_branch TEXT NOT NULL,
    old_sha         TEXT NOT NULL,
    new_sha         TEXT NOT NULL,
    result          TEXT NOT NULL,
    started_at      BIGINT NOT NULL,
    finished_at     BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX force_publish_audit_repo ON force_publish_audit (repo, started_at);

-- +goose Down
DROP TABLE force_publish_audit;
ALTER TABLE repos DROP COLUMN upstream_allow_trunk_force_push;
