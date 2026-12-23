package appstate

import (
	"context"
	"fmt"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// listSnapshots lists the history and the conflicts of a user's slot.
func (m *Module) listSnapshots(ctx context.Context, userID string, req *combinev1.ListAppStateSnapshotsRequest) (*combinev1.ListAppStateSnapshotsResponse, error) {
	size, after, err := page(req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	if !plainText(req.GetSlotId()) {
		return nil, errNotFound
	}
	if _, err := m.store.slot(ctx, m.store.db, userID, req.GetSlotId()); err != nil {
		return nil, err
	}

	// One more than the page tells whether there is another.
	snaps, err := m.store.listSnapshots(ctx, snapshotFilter{
		slotID:    req.GetSlotId(),
		conflicts: req.GetConflictsOnly(),
		after:     after,
		limit:     size + 1,
	})
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateSnapshotsResponse{}
	if len(snaps) > size {
		snaps = snaps[:size]
		last := snaps[size-1]
		resp.NextPageToken = pagePosition{last.createdAt, last.id}.token()
	}
	for _, s := range snaps {
		resp.Snapshots = append(resp.Snapshots, s.proto())
	}
	return resp, nil
}

// discardConflict deletes a conflict of the user for good. Any other snapshot is
// not found, so this cannot delete history.
func (m *Module) discardConflict(ctx context.Context, userID, snapshotID string) error {
	if !plainText(snapshotID) {
		return errNotFound
	}
	if err := m.store.locked(ctx, userID, func(tx tx) error {
		if err := tx.deleteConflict(ctx, userID, snapshotID); err != nil {
			return err
		}
		return tx.withdrawDeleted(ctx, userID, m.now().UnixMicro())
	}); err != nil {
		return err
	}
	m.deleteUnused(ctx, userID)
	return nil
}

// snapshotFilter selects snapshots of one slot. The caller must check whose it is.
type snapshotFilter struct {
	slotID    string
	conflicts bool // only conflicts
	after     *pagePosition
	limit     int
}

// listSnapshots returns the newest first.
func (s *store) listSnapshots(ctx context.Context, f snapshotFilter) ([]snapshot, error) {
	from, args := `(SELECT * FROM app_state_snapshots WHERE slot_id = ?`, []any{f.slotID}
	if f.conflicts {
		from += ` AND revision = 0`
	}
	if f.after != nil {
		from += ` AND (created_at, id) < (?, ?)`
		args = append(args, f.after.updatedAt, f.after.id)
	}
	// The limit counts snapshots, not their files.
	from += ` ORDER BY created_at DESC, id DESC LIMIT ?)`
	return s.snapshots(ctx, s.db, from, ` ORDER BY s.created_at DESC, s.id DESC`, append(args, f.limit)...)
}

// deleteConflict returns errNotFound unless the user has the snapshot and it is a
// conflict.
func (t tx) deleteConflict(ctx context.Context, userID, snapshotID string) error {
	n, err := t.exec(ctx, `DELETE FROM app_state_snapshots WHERE id = ? AND revision = 0
		AND slot_id IN (SELECT id FROM app_state_slots WHERE user_id = ?)`, snapshotID, userID)
	if err != nil {
		return fmt.Errorf("delete conflict: %w", err)
	}
	if n == 0 {
		return errNotFound
	}
	return nil
}
