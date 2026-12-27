package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// invitationState takes the time as its argument.
const invitationState = `(CASE WHEN state = 'pending' AND expires_at <= ? THEN 'expired' ELSE state END)`

const invitationColumns = `id, snapshot_id, sender_id, sender_name, recipient_id, recipient_name, label, project_id, app_id,
	source_digest, destination_digest, size, created_at, expires_at, accepted_slot_id, ` + invitationState

func scanInvitation(i *appstate.Invitation, row interface{ Scan(...any) error }) error {
	return row.Scan(&i.ID, &i.SnapshotID, &i.SenderID, &i.SenderName, &i.RecipientID, &i.RecipientName, &i.Label, &i.ProjectID, &i.AppID,
		&i.SourceDigest, &i.DestinationDigest, &i.Size, &i.CreatedAt, &i.ExpiresAt, &i.AcceptedSlotID, &i.State)
}

// Invitation returns that of anyone: the caller must check whose it is.
func (r reader) Invitation(ctx context.Context, id string, now int64) (*appstate.Invitation, error) {
	var i appstate.Invitation
	err := scanInvitation(&i, r.q.QueryRowContext(ctx, r.bind(`SELECT `+invitationColumns+` FROM app_state_invitations WHERE id = ?`), now, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, appstate.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read invitation: %w", err)
	}
	return &i, nil
}

// AcceptedWith returns the invitation that a user accepted with a key, or "",
// and the label they asked for.
func (r reader) AcceptedWith(ctx context.Context, userID, key string) (id, label string, err error) {
	err = r.q.QueryRowContext(ctx, r.bind(`SELECT id, accept_label FROM app_state_invitations WHERE recipient_id = ? AND accept_key = ?`), userID, key).Scan(&id, &label)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("find accepted invitation: %w", err)
	}
	return id, label, nil
}

// ListInvitations returns the newest first.
func (s *Store) ListInvitations(ctx context.Context, f appstate.InvitationFilter, now int64) ([]appstate.Invitation, error) {
	side := "recipient_id"
	if f.Sent {
		side = "sender_id"
	}
	query, args := `SELECT `+invitationColumns+` FROM app_state_invitations WHERE `+side+` = ?`, []any{now, f.UserID}
	if f.State != "" {
		query += ` AND ` + invitationState + ` = ?`
		args = append(args, now, f.State)
	}
	if f.SnapshotID != "" {
		query += ` AND snapshot_id = ?`
		args = append(args, f.SnapshotID)
	}
	if f.After != nil {
		query += ` AND (created_at, id) < (?, ?)`
		args = append(args, f.After.At, f.After.ID)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), append(args, f.Limit)...)
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}
	defer rows.Close()
	var out []appstate.Invitation
	for rows.Next() {
		var i appstate.Invitation
		if err := scanInvitation(&i, rows); err != nil {
			return nil, fmt.Errorf("list invitations: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// OwnSnapshot returns the slot and the size of a user's snapshot, or
// ErrNotFound.
func (r reader) OwnSnapshot(ctx context.Context, userID, snapshotID string) (*appstate.Slot, int64, error) {
	var slotID string
	var size int64
	err := r.q.QueryRowContext(ctx, r.bind(`SELECT slot_id, size FROM app_state_snapshots WHERE id = ?`), snapshotID).Scan(&slotID, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, appstate.ErrNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("find snapshot: %w", err)
	}
	sl, err := r.Slot(ctx, userID, slotID)
	return sl, size, err
}

// Invite saves an invitation. If the same one is still pending, it gets the new
// expiry instead, and a label if its own was cleared.
func (t tx) Invite(ctx context.Context, i appstate.Invitation) (*appstate.Invitation, error) {
	var out appstate.Invitation
	err := scanInvitation(&out, t.q.QueryRowContext(ctx, t.bind(`UPDATE app_state_invitations SET expires_at = ?, label = CASE WHEN label = '' THEN ? ELSE label END
		WHERE sender_id = ? AND recipient_id = ? AND snapshot_id = ? AND destination_digest = ? AND state = 'pending' AND expires_at > ?
		RETURNING `+invitationColumns),
		i.ExpiresAt, i.Label, i.SenderID, i.RecipientID, i.SnapshotID, i.DestinationDigest, i.CreatedAt, i.CreatedAt))
	if err == nil {
		return &out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("renew invitation: %w", err)
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_invitations
		(id, snapshot_id, sender_id, sender_name, recipient_id, recipient_name, label, project_id, app_id, source_digest, destination_digest, size, state, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		i.ID, i.SnapshotID, i.SenderID, i.SenderName, i.RecipientID, i.RecipientName, i.Label, i.ProjectID, i.AppID,
		i.SourceDigest, i.DestinationDigest, i.Size, i.State, i.CreatedAt, i.ExpiresAt); err != nil {
		return nil, fmt.Errorf("insert invitation: %w", err)
	}
	return &i, nil
}

// CloseInvitation saves the new state of i, or returns ErrInvitationClosed if it
// is not pending any more. Only one of two that race gets through.
func (t tx) CloseInvitation(ctx context.Context, i appstate.Invitation, now int64) error {
	n, err := t.exec(ctx, `UPDATE app_state_invitations SET state = ?, accept_key = ?, accept_label = ?, accepted_slot_id = ?
		WHERE id = ? AND state = 'pending' AND expires_at > ?`, i.State, i.AcceptKey, i.AcceptLabel, i.AcceptedSlotID, i.ID, now)
	if err != nil {
		return fmt.Errorf("close invitation: %w", err)
	}
	if n == 0 {
		return appstate.ErrInvitationClosed
	}
	return nil
}

// WithdrawDeleted withdraws the user's pending invitations to snapshots that are
// gone. Call it after deleting any that may have been shared.
func (t tx) WithdrawDeleted(ctx context.Context, userID string, now int64) error {
	if _, err := t.exec(ctx, `UPDATE app_state_invitations SET state = 'withdrawn' WHERE sender_id = ? AND state = 'pending' AND expires_at > ?
		AND NOT EXISTS (SELECT 1 FROM app_state_snapshots s WHERE s.id = app_state_invitations.snapshot_id)`, userID, now); err != nil {
		return fmt.Errorf("withdraw invitations: %w", err)
	}
	return nil
}

// clearInvitationLabels clears the label on all that the user sent or received,
// for both people, and the label the user gave when accepting. The rows stay.
func (t tx) clearInvitationLabels(ctx context.Context, userID string) error {
	if _, err := t.exec(ctx, `UPDATE app_state_invitations SET label = '' WHERE (sender_id = ? OR recipient_id = ?) AND label <> ''`, userID, userID); err != nil {
		return fmt.Errorf("clear labels of invitations: %w", err)
	}
	if _, err := t.exec(ctx, `UPDATE app_state_invitations SET accept_label = '' WHERE recipient_id = ? AND accept_label <> ''`, userID); err != nil {
		return fmt.Errorf("clear accept labels of invitations: %w", err)
	}
	return nil
}

// CopySnapshot saves a new slot, and as its snapshot a copy of the files of
// another one.
func (t tx) CopySnapshot(ctx context.Context, fromID string, to appstate.Slot, snap appstate.Snapshot) error {
	if err := t.insertSlot(ctx, t.tx, to); err != nil {
		return err
	}
	if err := t.insertSnapshotRow(ctx, snap); err != nil {
		return err
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshot_files (snapshot_id, path, user_id, sha256, size)
		SELECT ?, path, ?, sha256, size FROM app_state_snapshot_files WHERE snapshot_id = ?`, snap.ID, to.UserID, fromID); err != nil {
		return fmt.Errorf("copy files of a snapshot: %w", err)
	}
	return nil
}

// InsertObjects implements appstate.Tx.
func (t tx) InsertObjects(ctx context.Context, userID string, shas []string) error {
	for _, sha := range shas {
		if _, err := t.exec(ctx, `INSERT INTO app_state_objects (user_id, sha256) VALUES (?, ?) ON CONFLICT DO NOTHING`, userID, sha); err != nil {
			return fmt.Errorf("insert object: %w", err)
		}
	}
	return nil
}

// CountObjects returns how many of the contents the user has a row for.
func (t tx) CountObjects(ctx context.Context, userID string, shas []string) (n int, err error) {
	if len(shas) == 0 {
		return 0, nil
	}
	args := []any{userID}
	for _, sha := range shas {
		args = append(args, sha)
	}
	if err := t.q.QueryRowContext(ctx, t.bind(`SELECT COUNT(*) FROM app_state_objects WHERE user_id = ? AND sha256 IN (?`+
		strings.Repeat(`, ?`, len(shas)-1)+`)`), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count objects: %w", err)
	}
	return n, nil
}
