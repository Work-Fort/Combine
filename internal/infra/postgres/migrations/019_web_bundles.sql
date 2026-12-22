-- +goose Up
-- Private web bundles. File contents are stored once per project and shared by
-- its bundles. Times are Unix seconds.
CREATE TABLE web_bundle_objects (
    project_id TEXT NOT NULL,
    sha256     TEXT NOT NULL,
    size       BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (project_id, sha256)
);

CREATE TABLE web_bundles (
    project_id TEXT NOT NULL,
    digest     TEXT NOT NULL,
    manifest   TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (project_id, digest)
);

CREATE TABLE web_bundle_contents (
    project_id TEXT NOT NULL,
    digest     TEXT NOT NULL,
    sha256     TEXT NOT NULL,
    PRIMARY KEY (project_id, digest, sha256),
    FOREIGN KEY (project_id, digest) REFERENCES web_bundles(project_id, digest) ON DELETE CASCADE
);
CREATE INDEX web_bundle_contents_object ON web_bundle_contents (project_id, sha256);

-- One receipt per job and game. upload_id lets a repeated complete call find it.
CREATE TABLE web_bundle_receipts (
    project_id  TEXT NOT NULL,
    game_id     TEXT NOT NULL,
    job_id      TEXT NOT NULL,
    upload_id   TEXT NOT NULL UNIQUE,
    source_sha  TEXT NOT NULL,
    digest      TEXT NOT NULL,
    uploaded_at BIGINT NOT NULL,
    PRIMARY KEY (project_id, game_id, job_id),
    FOREIGN KEY (project_id, digest) REFERENCES web_bundles(project_id, digest)
);

-- Uploads in progress. Each reserves the size of its contents that have no row
-- in web_bundle_objects.
CREATE TABLE web_bundle_uploads (
    id         TEXT PRIMARY KEY,
    project_id TEXT NOT NULL,
    game_id    TEXT NOT NULL,
    job_id     TEXT NOT NULL,
    source_sha TEXT NOT NULL,
    digest     TEXT NOT NULL,
    manifest   TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    UNIQUE (project_id, game_id, job_id)
);

CREATE TABLE web_bundle_upload_contents (
    upload_id  TEXT NOT NULL REFERENCES web_bundle_uploads(id) ON DELETE CASCADE,
    project_id TEXT NOT NULL,
    sha256     TEXT NOT NULL,
    size       BIGINT NOT NULL,
    PRIMARY KEY (upload_id, sha256)
);
CREATE INDEX web_bundle_upload_contents_object ON web_bundle_upload_contents (project_id, sha256);

-- +goose Down
DROP TABLE web_bundle_upload_contents;
DROP TABLE web_bundle_uploads;
DROP TABLE web_bundle_receipts;
DROP TABLE web_bundle_contents;
DROP TABLE web_bundles;
DROP TABLE web_bundle_objects;
