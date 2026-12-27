-- +goose Up
-- Lasting access to one repository on a forge that a person gave Combine
-- (workfort/combine/v1/import_source.proto). The token is in forge_credentials;
-- nothing here says anything about it. The times are in Unix milliseconds, and 0
-- means not set.
CREATE TABLE forge_grants (
    id             TEXT PRIMARY KEY,
    credential_id  TEXT NOT NULL,
    owner_issuer   TEXT NOT NULL,
    owner_subject  TEXT NOT NULL,
    account_id     TEXT NOT NULL,
    account_login  TEXT NOT NULL,
    team_id        TEXT NOT NULL,
    project_id     TEXT NOT NULL,
    -- 0 until it is bound. There is no foreign key: the grant outlives the repository.
    repo_id        BIGINT NOT NULL,
    provider       TEXT NOT NULL,
    -- The OWNER/REPO that the credential is for.
    scope          TEXT NOT NULL,
    is_new         BOOLEAN NOT NULL,
    forge_repo_id  TEXT NOT NULL,
    name           TEXT NOT NULL,
    visibility     TEXT NOT NULL,
    default_branch TEXT NOT NULL,
    -- A JSON array.
    actions        TEXT NOT NULL,
    eligibility    TEXT NOT NULL,
    state          TEXT NOT NULL CHECK (state IN ('pending', 'active', 'revoked', 'invalidated')),
    -- What has reserved a pending grant, and whether that is an import.
    operation      TEXT NOT NULL,
    is_import      BOOLEAN NOT NULL,
    -- When the forge was asked to create the repository.
    create_at      BIGINT NOT NULL,
    created_at     BIGINT NOT NULL,
    pending_until  BIGINT NOT NULL,
    ended_at       BIGINT NOT NULL,
    ended_reason   TEXT NOT NULL,
    revision       BIGINT NOT NULL,
    -- Whether the token of an ended grant is certainly gone.
    disposed       BOOLEAN NOT NULL,
    CHECK (state <> 'active' OR (repo_id > 0 AND project_id <> '' AND forge_repo_id <> ''))
);
CREATE INDEX forge_grants_owner ON forge_grants (owner_issuer, owner_subject, created_at, id);
CREATE INDEX forge_grants_open ON forge_grants (disposed);
CREATE INDEX forge_grants_repo ON forge_grants (repo_id);

-- The upstream of such a repository is only reached with a grant, never with the
-- access of the server. It stays so when the grant has ended.
ALTER TABLE repos ADD COLUMN upstream_by_grant BOOLEAN NOT NULL DEFAULT FALSE;

-- The grant that an import has reserved.
ALTER TABLE repo_imports ADD COLUMN grant_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE repo_imports DROP COLUMN grant_id;
ALTER TABLE repos DROP COLUMN upstream_by_grant;
DROP TABLE forge_grants;
