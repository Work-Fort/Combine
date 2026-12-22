-- +goose Up

-- What a slot was forked from. Its project and app are the slot's own. The slot
-- ID stays empty if another user shared the snapshot.
ALTER TABLE app_state_slots ADD COLUMN origin_slot_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app_state_slots ADD COLUMN origin_digest TEXT NOT NULL DEFAULT '';
-- Who shared the first snapshot of the slot, or of the slot it was forked from.
ALTER TABLE app_state_slots ADD COLUMN shared_by_id TEXT NOT NULL DEFAULT '';
ALTER TABLE app_state_slots ADD COLUMN shared_by_name TEXT NOT NULL DEFAULT '';

-- One snapshot offered to one person. The row outlives the snapshot, so it does
-- not refer to it.
CREATE TABLE app_state_invitations (
    id                 TEXT PRIMARY KEY,
    snapshot_id        TEXT NOT NULL,
    sender_id          TEXT NOT NULL,
    sender_name        TEXT NOT NULL,
    recipient_id       TEXT NOT NULL,
    recipient_name     TEXT NOT NULL,
    label              TEXT NOT NULL,
    project_id         TEXT NOT NULL,
    app_id             TEXT NOT NULL,
    source_digest      TEXT NOT NULL,
    destination_digest TEXT NOT NULL,
    size               BIGINT NOT NULL,
    -- pending, accepted, declined or withdrawn. A pending one past expires_at
    -- has expired.
    state              TEXT NOT NULL,
    created_at         BIGINT NOT NULL,
    expires_at         BIGINT NOT NULL,
    -- Set when it is accepted, to answer retries.
    accept_key         TEXT NOT NULL DEFAULT '',
    accept_label       TEXT NOT NULL DEFAULT '',
    accepted_slot_id   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX app_state_invitations_sent ON app_state_invitations (sender_id, created_at, id);
CREATE INDEX app_state_invitations_received ON app_state_invitations (recipient_id, created_at, id);
CREATE INDEX app_state_invitations_by_snapshot ON app_state_invitations (snapshot_id);
CREATE UNIQUE INDEX app_state_invitations_by_key ON app_state_invitations (recipient_id, accept_key) WHERE accept_key <> '';

-- +goose Down
DROP TABLE app_state_invitations;
ALTER TABLE app_state_slots DROP COLUMN shared_by_name;
ALTER TABLE app_state_slots DROP COLUMN shared_by_id;
ALTER TABLE app_state_slots DROP COLUMN origin_digest;
ALTER TABLE app_state_slots DROP COLUMN origin_slot_id;
