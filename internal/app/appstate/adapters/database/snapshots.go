package database

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// ListSnapshots returns the newest first.
func (s *Store) ListSnapshots(ctx context.Context, f appstate.SnapshotFilter) ([]appstate.Snapshot, error) {
	from, args := `(SELECT * FROM app_state_snapshots WHERE slot_id = ?`, []any{f.SlotID}
	if f.Conflicts {
		from += ` AND revision = 0`
	}
	if f.After != nil {
		from += ` AND (created_at, id) < (?, ?)`
		args = append(args, f.After.At, f.After.ID)
	}
	// The limit counts snapshots, not their files.
	from += ` ORDER BY created_at DESC, id DESC LIMIT ?)`
	return s.snapshots(ctx, from, ` ORDER BY s.created_at DESC, s.id DESC`, append(args, f.Limit)...)
}

// DeleteConflict returns ErrNotFound unless the user has the snapshot and it is a
// conflict.
func (t tx) DeleteConflict(ctx context.Context, userID, snapshotID string) error {
	n, err := t.exec(ctx, `DELETE FROM app_state_snapshots WHERE id = ? AND revision = 0
		AND slot_id IN (SELECT id FROM app_state_slots WHERE user_id = ?)`, snapshotID, userID)
	if err != nil {
		return fmt.Errorf("delete conflict: %w", err)
	}
	if n == 0 {
		return appstate.ErrNotFound
	}
	return nil
}
