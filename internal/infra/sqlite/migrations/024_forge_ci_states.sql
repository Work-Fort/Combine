-- +goose Up
-- The last CI state read from the upstream forge for a commit, so pull request
-- lists have it right after a restart. An empty state means the commit had no
-- checks. checked_at is Unix seconds.
CREATE TABLE forge_ci_states (
    repo_id    INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    sha        TEXT NOT NULL,
    state      TEXT NOT NULL,
    checked_at BIGINT NOT NULL,
    PRIMARY KEY (repo_id, sha)
);
CREATE INDEX idx_forge_ci_states_checked_at ON forge_ci_states(checked_at);

-- +goose Down
DROP TABLE forge_ci_states;
