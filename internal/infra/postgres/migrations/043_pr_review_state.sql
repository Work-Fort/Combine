-- +goose Up
-- What a user has not finished of their review of a pull request: the files they marked
-- as viewed, and the comments they have not sent. The lists are JSON.
CREATE TABLE pull_request_review_states (
    pull_request_id BIGINT NOT NULL REFERENCES pull_requests(id) ON DELETE CASCADE,
    identity_id     TEXT NOT NULL REFERENCES identities(id) ON DELETE CASCADE,
    -- The head at which the files were viewed.
    head_sha        TEXT NOT NULL,
    viewed_files    TEXT NOT NULL,
    drafts          TEXT NOT NULL,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (pull_request_id, identity_id)
);

-- +goose Down
DROP TABLE pull_request_review_states;
