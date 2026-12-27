package appstate

import (
	"context"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// ListSnapshots lists the history and the conflicts of a user's slot.
func (m *Module) ListSnapshots(ctx context.Context, userID string, req *combinev1.ListAppStateSnapshotsRequest) (*combinev1.ListAppStateSnapshotsResponse, error) {
	size, after, err := page(req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	if !plainText(req.GetSlotId()) {
		return nil, ErrNotFound
	}
	if _, err := m.store.Slot(ctx, userID, req.GetSlotId()); err != nil {
		return nil, err
	}

	// One more than the page tells whether there is another.
	snaps, err := m.store.ListSnapshots(ctx, SnapshotFilter{
		SlotID:    req.GetSlotId(),
		Conflicts: req.GetConflictsOnly(),
		After:     after,
		Limit:     size + 1,
	})
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateSnapshotsResponse{}
	if len(snaps) > size {
		snaps = snaps[:size]
		last := snaps[size-1]
		resp.NextPageToken = Position{last.CreatedAt, last.ID}.token()
	}
	for _, s := range snaps {
		resp.Snapshots = append(resp.Snapshots, s.proto())
	}
	return resp, nil
}

// DiscardConflict deletes a conflict of the user for good. Any other snapshot is
// not found, so this cannot delete history.
func (m *Module) DiscardConflict(ctx context.Context, userID, snapshotID string) error {
	if !plainText(snapshotID) {
		return ErrNotFound
	}
	if err := m.store.Locked(ctx, userID, func(tx Tx) error {
		if err := tx.DeleteConflict(ctx, userID, snapshotID); err != nil {
			return err
		}
		return tx.WithdrawDeleted(ctx, userID, m.now().UnixMicro())
	}); err != nil {
		return err
	}
	m.deleteUnused(ctx, userID)
	return nil
}
