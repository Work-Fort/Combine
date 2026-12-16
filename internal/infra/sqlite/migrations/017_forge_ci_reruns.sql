-- +goose Up
-- Re-runs of failed CI jobs requested through Combine, at most a few per head
-- commit. seq numbers the re-runs of a commit from 1, so concurrent requests
-- cannot both take the last one. created_at is Unix seconds.
CREATE TABLE forge_ci_reruns (
    repo_id    INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    head_sha   TEXT NOT NULL,
    seq        INTEGER NOT NULL,
    run_id     BIGINT NOT NULL,
    actor_id   TEXT NOT NULL,
    actor_name TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (repo_id, head_sha, seq)
);

-- +goose Down
DROP TABLE forge_ci_reruns;
