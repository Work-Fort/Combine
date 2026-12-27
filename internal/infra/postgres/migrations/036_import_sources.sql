-- +goose Up
-- Repositories that a person can read with their own token, each for one import
-- (workfort/combine/v1/import_source.proto). The token isn't here: credential_id
-- names it in forge_credentials, encrypted. The provider and its IDs are opaque.
-- The times are in Unix milliseconds.
CREATE TABLE import_sources (
    ref                 TEXT PRIMARY KEY,
    owner_issuer        TEXT NOT NULL,
    owner_subject       TEXT NOT NULL,
    team_id             TEXT NOT NULL,
    provider            TEXT NOT NULL,
    source_url          TEXT NOT NULL,
    source_host         TEXT NOT NULL,
    source_owner        TEXT NOT NULL,
    source_name         TEXT NOT NULL,
    source_repo_id      TEXT NOT NULL,
    visibility          TEXT NOT NULL,
    default_branch      TEXT NOT NULL,
    can_push            BOOLEAN NOT NULL,
    account_id          TEXT NOT NULL,
    account_login       TEXT NOT NULL,
    credential_id       TEXT NOT NULL UNIQUE,
    credential_revision BIGINT NOT NULL DEFAULT 0,
    -- The import that used it, or empty.
    operation_id        TEXT NOT NULL DEFAULT '',
    created_at          BIGINT NOT NULL,
    expires_at          BIGINT NOT NULL
);
-- The import source that an import reads, or empty for a public one.
ALTER TABLE repo_imports ADD COLUMN import_ref TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE repo_imports DROP COLUMN import_ref;
DROP TABLE import_sources;
