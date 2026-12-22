-- +goose Up

-- A snapshot kept from a stale write has revision 0, and a slot can have many.
DROP INDEX app_state_snapshots_by_revision;
CREATE UNIQUE INDEX app_state_snapshots_by_revision ON app_state_snapshots (slot_id, revision) WHERE revision > 0;
CREATE INDEX app_state_snapshots_by_slot ON app_state_snapshots (slot_id, revision);

-- The sum of all files, also where several have the same content.
ALTER TABLE app_state_snapshots ADD COLUMN size BIGINT NOT NULL DEFAULT 0;
UPDATE app_state_snapshots SET size = COALESCE(
    (SELECT SUM(f.size) FROM app_state_snapshot_files f WHERE f.snapshot_id = app_state_snapshots.id), 0);

ALTER TABLE app_state_writes ADD COLUMN size BIGINT NOT NULL DEFAULT 0;
UPDATE app_state_writes SET size = COALESCE(
    (SELECT SUM(f.size) FROM app_state_write_files f WHERE f.write_id = app_state_writes.id), 0);
ALTER TABLE app_state_writes ADD COLUMN created_at BIGINT NOT NULL DEFAULT 0;
-- When the write got its result, and the slot's current revision after it.
ALTER TABLE app_state_writes ADD COLUMN finished_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE app_state_writes ADD COLUMN result_revision BIGINT NOT NULL DEFAULT 0;
UPDATE app_state_writes SET result_revision = expected_revision + 1, finished_at = COALESCE(
    (SELECT s.created_at FROM app_state_snapshots s WHERE s.id = app_state_writes.snapshot_id), 0)
    WHERE state = 'complete';
-- Stale writes were not kept before. A retry sends them again, and is kept.
DELETE FROM app_state_writes WHERE state = 'stale';

DROP INDEX app_state_writes_by_slot;
CREATE INDEX app_state_writes_by_slot ON app_state_writes (slot_id, created_at);
CREATE INDEX app_state_writes_open ON app_state_writes (user_id) WHERE state = 'open';

-- +goose Down
DROP INDEX app_state_writes_open;
DROP INDEX app_state_writes_by_slot;
CREATE INDEX app_state_writes_by_slot ON app_state_writes (slot_id);
DELETE FROM app_state_writes WHERE state = 'stale';
ALTER TABLE app_state_writes DROP COLUMN result_revision;
ALTER TABLE app_state_writes DROP COLUMN finished_at;
ALTER TABLE app_state_writes DROP COLUMN created_at;
ALTER TABLE app_state_writes DROP COLUMN size;
DELETE FROM app_state_snapshots WHERE revision = 0;
ALTER TABLE app_state_snapshots DROP COLUMN size;
DROP INDEX app_state_snapshots_by_slot;
DROP INDEX app_state_snapshots_by_revision;
CREATE UNIQUE INDEX app_state_snapshots_by_revision ON app_state_snapshots (slot_id, revision);
