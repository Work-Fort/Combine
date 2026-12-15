-- +goose Up
ALTER TABLE repos ADD COLUMN upstream_events BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE repos ADD COLUMN upstream_release_workflow TEXT NOT NULL DEFAULT 'Release';

INSERT INTO settings (key, value) VALUES ('upstream_events_poll_interval', '60s') ON CONFLICT (key) DO NOTHING;
INSERT INTO settings (key, value) VALUES ('upstream_events_retention_days', '30') ON CONFLICT (key) DO NOTHING;

-- All times in these tables are Unix seconds.

-- One feed per repo. Every writer updates this row first, which serializes
-- sequence numbers: a reader can never see N+1 before N.
CREATE TABLE upstream_feeds (
    repo_id  INTEGER PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
    feed_id  TEXT NOT NULL,
    last_seq BIGINT NOT NULL DEFAULT 0,
    version  BIGINT NOT NULL DEFAULT 0
);

CREATE TABLE upstream_events (
    repo_id            INTEGER NOT NULL REFERENCES upstream_feeds(repo_id) ON DELETE CASCADE,
    seq                BIGINT NOT NULL,
    event_id           TEXT NOT NULL,
    source             TEXT NOT NULL,
    upstream_repo      TEXT NOT NULL,
    type               TEXT NOT NULL,
    action             TEXT NOT NULL,
    result             TEXT NOT NULL,
    occurred_at        BIGINT NOT NULL,
    recorded_at        BIGINT NOT NULL,
    backfill           BOOLEAN NOT NULL,
    actor              TEXT NOT NULL,
    author_association TEXT NOT NULL,
    url                TEXT NOT NULL,
    title              TEXT NOT NULL,
    commit_sha         TEXT NOT NULL,
    branch             TEXT NOT NULL,
    head_repo          TEXT NOT NULL,
    number             BIGINT NOT NULL,
    run_id             BIGINT NOT NULL,
    run_attempt        BIGINT NOT NULL,
    tag                TEXT NOT NULL,
    PRIMARY KEY (repo_id, seq),
    UNIQUE (repo_id, event_id)
);
CREATE INDEX upstream_events_recorded_at ON upstream_events (recorded_at);

CREATE TABLE upstream_poll_state (
    repo_id         INTEGER NOT NULL REFERENCES upstream_feeds(repo_id) ON DELETE CASCADE,
    source          TEXT NOT NULL,
    state           TEXT NOT NULL,
    status          TEXT NOT NULL,
    error           TEXT NOT NULL,
    last_poll_at    BIGINT NOT NULL,
    last_success_at BIGINT NOT NULL,
    PRIMARY KEY (repo_id, source)
);

-- Last known state of upstream objects, compared with each poll to derive events.
CREATE TABLE upstream_items (
    repo_id    INTEGER NOT NULL REFERENCES upstream_feeds(repo_id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    item_key   TEXT NOT NULL,
    data       TEXT NOT NULL,
    active     BOOLEAN NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (repo_id, kind, item_key)
);

-- +goose Down
DROP TABLE upstream_items;
DROP TABLE upstream_poll_state;
DROP TABLE upstream_events;
DROP TABLE upstream_feeds;
DELETE FROM settings WHERE key IN ('upstream_events_poll_interval', 'upstream_events_retention_days');
ALTER TABLE repos DROP COLUMN upstream_release_workflow;
ALTER TABLE repos DROP COLUMN upstream_events;
