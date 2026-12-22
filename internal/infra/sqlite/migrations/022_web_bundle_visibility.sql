-- +goose Up
-- Every change of who may open the builds promoted on a channel. The highest
-- revision of a channel applies; without one it is "team". Rows are never
-- changed. Times are Unix seconds.
CREATE TABLE web_bundle_visibility (
    project_id      TEXT NOT NULL,
    app_id          TEXT NOT NULL,
    channel         TEXT NOT NULL,
    revision        BIGINT NOT NULL,
    visibility      TEXT NOT NULL,
    changed_by      TEXT NOT NULL,
    changed_by_name TEXT NOT NULL,
    changed_at      BIGINT NOT NULL,
    PRIMARY KEY (project_id, app_id, channel, revision)
);

-- +goose Down
DROP TABLE web_bundle_visibility;
