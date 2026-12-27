package database

import (
	"context"
	"fmt"
)

// DeleteSlots returns the IDs of the slots that it deleted. If slotID is empty,
// it also clears the labels on the user's invitations.
func (t tx) DeleteSlots(ctx context.Context, userID, slotID string, now int64) ([]string, error) {
	// Two people who invited each other change the same invitations. One at a
	// time, so that they cannot wait for each other.
	if err := t.lock(ctx, "app_state_deletions"); err != nil {
		return nil, err
	}
	if slotID == "" {
		if err := t.clearInvitationLabels(ctx, userID); err != nil {
			return nil, err
		}
	}
	where, args := ` WHERE user_id = ?`, []any{userID}
	if slotID != "" {
		where += ` AND id = ?`
		args = append(args, slotID)
	}
	ids, err := t.strings(ctx, `SELECT id FROM app_state_slots`+where, args...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	for _, id := range ids {
		if err := t.InsertDeletion(ctx, id, now); err != nil {
			return nil, err
		}
	}
	if _, err := t.exec(ctx, `DELETE FROM app_state_slots`+where, args...); err != nil {
		return nil, fmt.Errorf("delete slots: %w", err)
	}
	return ids, t.WithdrawDeleted(ctx, userID, now)
}

// InsertDeletion records that a slot was deleted.
func (t tx) InsertDeletion(ctx context.Context, slotID string, at int64) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_deletions (slot_id, deleted_at) VALUES (?, ?) ON CONFLICT DO NOTHING`, slotID, at); err != nil {
		return fmt.Errorf("record deletion: %w", err)
	}
	return nil
}

// Deletions returns when each deleted slot was deleted.
func (s *Store) Deletions(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT slot_id, deleted_at FROM app_state_deletions`)
	if err != nil {
		return nil, fmt.Errorf("list deletions: %w", err)
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("list deletions: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}

// UsersWithDeletedSlots implements appstate.Store.
func (s *Store) UsersWithDeletedSlots(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT user_id FROM app_state_slots WHERE id IN (SELECT slot_id FROM app_state_deletions)`)
}

// DeletedSlots implements appstate.Tx.
func (t tx) DeletedSlots(ctx context.Context, userID string) ([]string, error) {
	return t.strings(ctx, `SELECT id FROM app_state_slots WHERE user_id = ? AND id IN (SELECT slot_id FROM app_state_deletions)`, userID)
}
