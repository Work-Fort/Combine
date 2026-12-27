-- +goose Up
-- Repositories that contribute to an upstream through a fork of it
-- (RepoContribution in workfort/combine/v1/repo_provisioning.proto). The IDs are those of
-- the provider. Nothing is ever looked up by the names.
CREATE TABLE repo_contributions (
    repo_id             INTEGER PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
    provider            TEXT NOT NULL,
    upstream_repo_id    TEXT NOT NULL,
    fork_repo_id        TEXT NOT NULL,
    upstream_base_ref   TEXT NOT NULL,
    upstream_name       TEXT NOT NULL,
    fork_name           TEXT NOT NULL,
    upstream_visibility TEXT NOT NULL,
    fork_visibility     TEXT NOT NULL,
    fork_verified       BOOLEAN NOT NULL,
    account_id          TEXT NOT NULL,
    account_login       TEXT NOT NULL,
    revision            BIGINT NOT NULL,
    CHECK (upstream_repo_id <> '' AND fork_repo_id <> '' AND upstream_repo_id <> fork_repo_id)
);

-- The pull requests upstream that Combine opened. Only these are followed there.
CREATE TABLE contribution_pull_requests (
    repo_id      INTEGER NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
    number       BIGINT NOT NULL,
    head_branch  TEXT NOT NULL,
    head_sha     TEXT NOT NULL,
    base_ref     TEXT NOT NULL,
    is_open      BOOLEAN NOT NULL,
    -- In Unix milliseconds, 0 if it was never asked about.
    checked_at   BIGINT NOT NULL,
    etag         TEXT NOT NULL,
    etag_request TEXT NOT NULL,
    PRIMARY KEY (repo_id, number)
);

-- Set if forge_repo_id is a fork, for contributing to this repository.
ALTER TABLE forge_grants ADD COLUMN upstream_repo_id TEXT NOT NULL DEFAULT '';
ALTER TABLE forge_grants ADD COLUMN upstream_name TEXT NOT NULL DEFAULT '';
ALTER TABLE forge_grants ADD COLUMN upstream_visibility TEXT NOT NULL DEFAULT '';

-- Set if an import is for contributing through a fork.
ALTER TABLE repo_imports ADD COLUMN upstream_base_ref TEXT NOT NULL DEFAULT '';

-- Empty for older events.
ALTER TABLE upstream_events ADD COLUMN upstream_repo_id TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_events ADD COLUMN head_repo_id TEXT NOT NULL DEFAULT '';
ALTER TABLE upstream_events ADD COLUMN merge_sha TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE upstream_events DROP COLUMN merge_sha;
ALTER TABLE upstream_events DROP COLUMN head_repo_id;
ALTER TABLE upstream_events DROP COLUMN upstream_repo_id;
ALTER TABLE repo_imports DROP COLUMN upstream_base_ref;
ALTER TABLE forge_grants DROP COLUMN upstream_visibility;
ALTER TABLE forge_grants DROP COLUMN upstream_name;
ALTER TABLE forge_grants DROP COLUMN upstream_repo_id;
DROP TABLE contribution_pull_requests;
DROP TABLE repo_contributions;
