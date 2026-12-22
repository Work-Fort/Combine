-- +goose Up
-- Every promotion of a web bundle, rollbacks included. The highest revision of a
-- channel is live. Rows are never changed. Times are Unix seconds.
CREATE TABLE web_bundle_promotions (
    project_id  TEXT NOT NULL,
    game_id     TEXT NOT NULL,
    channel     TEXT NOT NULL,
    revision    BIGINT NOT NULL,
    source_sha  TEXT NOT NULL,
    digest      TEXT NOT NULL,
    promoted_by TEXT NOT NULL,
    promoted_at BIGINT NOT NULL,
    PRIMARY KEY (project_id, game_id, channel, revision),
    FOREIGN KEY (project_id, digest) REFERENCES web_bundles(project_id, digest)
);

-- +goose Down
DROP TABLE web_bundle_promotions;
