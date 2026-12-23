package appstate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// States of an invitation. Expired is never stored.
const (
	invitationPending   = "pending"
	invitationAccepted  = "accepted"
	invitationDeclined  = "declined"
	invitationWithdrawn = "withdrawn"
	invitationExpired   = "expired"
)

var invitationStates = []string{invitationPending, invitationAccepted, invitationDeclined, invitationWithdrawn, invitationExpired}

type invitation struct {
	id, snapshotID                  string
	senderID, senderName            string
	recipientID, recipientName      string
	label                           string
	projectID, appID                string
	sourceDigest, destinationDigest string
	size                            int64
	state                           string
	createdAt, expiresAt            int64 // Unix microseconds

	// Set when it is accepted.
	acceptKey, acceptLabel, acceptedSlotID string
}

// invitationState takes the time as its argument.
const invitationState = `(CASE WHEN state = 'pending' AND expires_at <= ? THEN 'expired' ELSE state END)`

const invitationColumns = `id, snapshot_id, sender_id, sender_name, recipient_id, recipient_name, label, project_id, app_id,
	source_digest, destination_digest, size, created_at, expires_at, accepted_slot_id, ` + invitationState

func (i *invitation) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&i.id, &i.snapshotID, &i.senderID, &i.senderName, &i.recipientID, &i.recipientName, &i.label, &i.projectID, &i.appID,
		&i.sourceDigest, &i.destinationDigest, &i.size, &i.createdAt, &i.expiresAt, &i.acceptedSlotID, &i.state)
}

// invitation returns that of anyone: the caller must check whose it is.
func (s *store) invitation(ctx context.Context, q rowQuerier, id string, now int64) (*invitation, error) {
	if !plainText(id) {
		return nil, errNotFound
	}
	var i invitation
	err := i.scan(q.QueryRowContext(ctx, s.bind(`SELECT `+invitationColumns+` FROM app_state_invitations WHERE id = ?`), now, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read invitation: %w", err)
	}
	return &i, nil
}

// acceptedWith returns the invitation that a user accepted with a key, or "",
// and the label they asked for.
func (s *store) acceptedWith(ctx context.Context, q rowQuerier, userID, key string) (id, label string, err error) {
	err = q.QueryRowContext(ctx, s.bind(`SELECT id, accept_label FROM app_state_invitations WHERE recipient_id = ? AND accept_key = ?`), userID, key).Scan(&id, &label)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("find accepted invitation: %w", err)
	}
	return id, label, nil
}

// invitationFilter selects what one user sent or received. Empty fields match
// everything.
type invitationFilter struct {
	userID            string
	sent              bool
	state, snapshotID string
	after             *pagePosition
	limit             int
}

// listInvitations returns the newest first.
func (s *store) listInvitations(ctx context.Context, f invitationFilter, now int64) ([]invitation, error) {
	side := "recipient_id"
	if f.sent {
		side = "sender_id"
	}
	query, args := `SELECT `+invitationColumns+` FROM app_state_invitations WHERE `+side+` = ?`, []any{now, f.userID}
	if f.state != "" {
		query += ` AND ` + invitationState + ` = ?`
		args = append(args, now, f.state)
	}
	if f.snapshotID != "" {
		query += ` AND snapshot_id = ?`
		args = append(args, f.snapshotID)
	}
	if f.after != nil {
		query += ` AND (created_at, id) < (?, ?)`
		args = append(args, f.after.updatedAt, f.after.id)
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, s.bind(query), append(args, f.limit)...)
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}
	defer rows.Close()
	var out []invitation
	for rows.Next() {
		var i invitation
		if err := i.scan(rows); err != nil {
			return nil, fmt.Errorf("list invitations: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// ownSnapshot returns the slot and the size of a user's snapshot, or
// errNotFound.
func (s *store) ownSnapshot(ctx context.Context, q rowQuerier, userID, snapshotID string) (*slot, int64, error) {
	if !plainText(snapshotID) {
		return nil, 0, errNotFound
	}
	var slotID string
	var size int64
	err := q.QueryRowContext(ctx, s.bind(`SELECT slot_id, size FROM app_state_snapshots WHERE id = ?`), snapshotID).Scan(&slotID, &size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, errNotFound
	}
	if err != nil {
		return nil, 0, fmt.Errorf("find snapshot: %w", err)
	}
	sl, err := s.slot(ctx, q, userID, slotID)
	return sl, size, err
}

// invite saves an invitation. If the same one is still pending, it gets the new
// expiry instead, and a label if its own was cleared.
func (t tx) invite(ctx context.Context, i invitation) (*invitation, error) {
	var out invitation
	err := out.scan(t.QueryRowContext(ctx, t.s.bind(`UPDATE app_state_invitations SET expires_at = ?, label = CASE WHEN label = '' THEN ? ELSE label END
		WHERE sender_id = ? AND recipient_id = ? AND snapshot_id = ? AND destination_digest = ? AND state = 'pending' AND expires_at > ?
		RETURNING `+invitationColumns),
		i.expiresAt, i.label, i.senderID, i.recipientID, i.snapshotID, i.destinationDigest, i.createdAt, i.createdAt))
	if err == nil {
		return &out, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("renew invitation: %w", err)
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_invitations
		(id, snapshot_id, sender_id, sender_name, recipient_id, recipient_name, label, project_id, app_id, source_digest, destination_digest, size, state, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		i.id, i.snapshotID, i.senderID, i.senderName, i.recipientID, i.recipientName, i.label, i.projectID, i.appID,
		i.sourceDigest, i.destinationDigest, i.size, i.state, i.createdAt, i.expiresAt); err != nil {
		return nil, fmt.Errorf("insert invitation: %w", err)
	}
	return &i, nil
}

// closeInvitation saves the new state of i, or returns errInvitationClosed if it
// is not pending any more. Only one of two that race gets through.
func (t tx) closeInvitation(ctx context.Context, i invitation, now int64) error {
	n, err := t.exec(ctx, `UPDATE app_state_invitations SET state = ?, accept_key = ?, accept_label = ?, accepted_slot_id = ?
		WHERE id = ? AND state = 'pending' AND expires_at > ?`, i.state, i.acceptKey, i.acceptLabel, i.acceptedSlotID, i.id, now)
	if err != nil {
		return fmt.Errorf("close invitation: %w", err)
	}
	if n == 0 {
		return errInvitationClosed
	}
	return nil
}

// withdrawDeleted withdraws the user's pending invitations to snapshots that are
// gone. Call it after deleting any that may have been shared.
func (t tx) withdrawDeleted(ctx context.Context, userID string, now int64) error {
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

// copySnapshot makes to a new slot with a copy of a snapshot as revision 1. The
// owner of the slot must have the contents already.
func (t tx) copySnapshot(ctx context.Context, snapshotID string, size int64, to slot, now time.Time) (*slot, error) {
	to.id, to.revision = uuid.NewString(), 1
	to.createdAt, to.updatedAt = now.UnixMicro(), now.UnixMicro()
	if err := t.s.insertSlot(ctx, t, to); err != nil {
		return nil, err
	}
	id := uuid.NewString()
	if err := t.insertSnapshotRow(ctx, snapshot{id: id, slotID: to.id, revision: 1, createdAt: to.createdAt, size: size}); err != nil {
		return nil, err
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshot_files (snapshot_id, path, user_id, sha256, size)
		SELECT ?, path, ?, sha256, size FROM app_state_snapshot_files WHERE snapshot_id = ?`, id, to.userID, snapshotID); err != nil {
		return nil, fmt.Errorf("copy files of a snapshot: %w", err)
	}
	return &to, nil
}

func (t tx) insertObjects(ctx context.Context, userID string, shas []string) error {
	for _, sha := range shas {
		if _, err := t.exec(ctx, `INSERT INTO app_state_objects (user_id, sha256) VALUES (?, ?) ON CONFLICT DO NOTHING`, userID, sha); err != nil {
			return fmt.Errorf("insert object: %w", err)
		}
	}
	return nil
}

// countObjects returns how many of the contents the user has a row for.
func (t tx) countObjects(ctx context.Context, userID string, shas []string) (n int, err error) {
	if len(shas) == 0 {
		return 0, nil
	}
	args := []any{userID}
	for _, sha := range shas {
		args = append(args, sha)
	}
	if err := t.QueryRowContext(ctx, t.s.bind(`SELECT COUNT(*) FROM app_state_objects WHERE user_id = ? AND sha256 IN (?`+
		strings.Repeat(`, ?`, len(shas)-1)+`)`), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count objects: %w", err)
	}
	return n, nil
}
