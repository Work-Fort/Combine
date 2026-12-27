package appstate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxRecipients limits one share.
const maxRecipients = 50

// mayUse returns errNotFound if the user may not use the build.
func (m *Module) mayUse(ctx context.Context, userID, projectID, appID, digest string) error {
	if m.access == nil {
		return ErrNotFound
	}
	ok, err := m.access.MayUse(ctx, userID, projectID, appID, digest)
	if err != nil {
		return fmt.Errorf("check access to a build: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

// ownSnapshot returns the slot and the size of a user's snapshot.
func ownSnapshot(ctx context.Context, r Reader, userID, snapshotID string) (*Slot, int64, error) {
	if !plainText(snapshotID) {
		return nil, 0, ErrNotFound
	}
	return r.OwnSnapshot(ctx, userID, snapshotID)
}

// findInvitation returns that of anyone: the caller must check whose it is.
func findInvitation(ctx context.Context, r Reader, id string, now int64) (*Invitation, error) {
	if !plainText(id) {
		return nil, ErrNotFound
	}
	return r.Invitation(ctx, id, now)
}

// copySnapshot makes to a new slot with a copy of a snapshot as revision 1. The
// owner of the slot must have the contents already.
func copySnapshot(ctx context.Context, tx Tx, snapshotID string, size int64, to Slot, now time.Time) (*Slot, error) {
	to.ID, to.Revision = uuid.NewString(), 1
	to.CreatedAt, to.UpdatedAt = now.UnixMicro(), now.UnixMicro()
	snap := Snapshot{ID: uuid.NewString(), SlotID: to.ID, Revision: 1, CreatedAt: to.CreatedAt, Size: size}
	if err := tx.CopySnapshot(ctx, snapshotID, to, snap); err != nil {
		return nil, err
	}
	return &to, nil
}

// destination returns the digest of the build that a copy of the slot's
// snapshot is for.
func destination(from *Slot, build *combinev1.AppStateBuild) (string, error) {
	if err := checkBuild("destination", build); err != nil {
		return "", err
	}
	if build.GetProjectId() != from.ProjectID || build.GetAppId() != from.AppID {
		return "", errWrongApp
	}
	return build.GetBundleDigest(), nil
}

// Fork copies one of the user's snapshots, a conflict included, into a new slot.
// The copy uses the same stored files.
func (m *Module) Fork(ctx context.Context, userID, snapshotID string, req *combinev1.ForkAppStateSnapshotRequest) (*combinev1.AppStateSlot, error) {
	label, err := checkLabel(req.GetLabel())
	if err != nil {
		return nil, err
	}
	from, _, err := ownSnapshot(ctx, m.store, userID, snapshotID)
	if err != nil {
		return nil, err
	}
	digest, err := destination(from, req.GetDestination())
	if err != nil {
		return nil, err
	}
	if err := m.mayUse(ctx, userID, from.ProjectID, from.AppID, digest); err != nil {
		return nil, err
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	var created *Slot
	err = m.store.Locked(ctx, userID, func(tx Tx) error {
		now := m.now()
		// Again, because it may be gone by now.
		from, size, err := ownSnapshot(ctx, tx, userID, snapshotID)
		if err != nil {
			return err
		}
		if err := m.checkSpace(ctx, tx, limits, userID, size, 0, true, now); err != nil {
			return err
		}
		created, err = copySnapshot(ctx, tx, snapshotID, size, Slot{
			UserID: userID, ProjectID: from.ProjectID, AppID: from.AppID, Digest: digest, Label: label,
			OriginSlotID: from.ID, OriginDigest: from.Digest, SharedByID: from.SharedByID, SharedByName: from.SharedByName,
		}, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created.proto(), nil
}

// Share invites people to copy one of the user's snapshots. Whoever still has a
// pending invitation to it for the same build gets that one renewed.
func (m *Module) Share(ctx context.Context, userID, snapshotID string, req *combinev1.ShareAppStateSnapshotRequest) ([]*combinev1.AppStateInvitation, error) {
	recipients := req.GetRecipientUserIds()
	if len(recipients) == 0 || len(recipients) > maxRecipients {
		return nil, invalid("recipient_user_ids must have 1 to %d entries", maxRecipients)
	}
	for i, id := range recipients {
		switch {
		case id == "" || len(id) > maxIDLength || !plainText(id):
			return nil, invalid("recipient_user_ids has an entry that is not valid")
		case id == userID:
			return nil, invalid("you cannot share with yourself; fork the snapshot instead")
		case slices.Contains(recipients[:i], id):
			return nil, invalid("recipient_user_ids names someone twice")
		}
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	now := m.now()
	expires := now.Add(limits.InvitationTTL)
	if at := req.GetExpiresAt(); at != nil {
		if !at.IsValid() || !at.AsTime().After(now) {
			return nil, invalid("expires_at must be in the future")
		}
		if at.AsTime().Before(expires) {
			expires = at.AsTime()
		}
	}
	from, _, err := ownSnapshot(ctx, m.store, userID, snapshotID)
	if err != nil {
		return nil, err
	}
	digest := from.Digest
	if req.GetDestination() != nil {
		if digest, err = destination(from, req.GetDestination()); err != nil {
			return nil, err
		}
	}
	// The sender too, or the answer would tell whether a build exists.
	for _, id := range append([]string{userID}, recipients...) {
		if err := m.mayUse(ctx, id, from.ProjectID, from.AppID, digest); err != nil {
			return nil, err
		}
	}
	names := make(map[string]string)
	for _, id := range append([]string{userID}, recipients...) {
		if names[id], err = m.displayName(ctx, id); err != nil {
			return nil, err
		}
	}

	var out []*combinev1.AppStateInvitation
	err = m.store.Locked(ctx, userID, func(tx Tx) error {
		from, size, err := ownSnapshot(ctx, tx, userID, snapshotID)
		if err != nil {
			return err
		}
		for _, id := range recipients {
			inv, err := tx.Invite(ctx, Invitation{
				ID: uuid.NewString(), SnapshotID: snapshotID,
				SenderID: userID, SenderName: names[userID], RecipientID: id, RecipientName: names[id],
				Label: from.Label, ProjectID: from.ProjectID, AppID: from.AppID, SourceDigest: from.Digest, DestinationDigest: digest,
				Size: size, State: InvitationPending, CreatedAt: now.UnixMicro(), ExpiresAt: expires.UnixMicro(),
			})
			if err != nil {
				return err
			}
			out = append(out, inv.proto(userID))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// displayName falls back to the ID.
func (m *Module) displayName(ctx context.Context, userID string) (string, error) {
	if m.name == nil {
		return userID, nil
	}
	name, err := m.name(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("find the name of a user: %w", err)
	}
	if name = strings.TrimSpace(name); name == "" || !plainText(name) {
		return userID, nil
	}
	return name, nil
}

// ListInvitations lists what a user sent or received.
func (m *Module) ListInvitations(ctx context.Context, userID string, req *combinev1.ListAppStateInvitationsRequest) (*combinev1.ListAppStateInvitationsResponse, error) {
	sent := req.GetDirection() == "sent"
	if !sent && req.GetDirection() != "received" {
		return nil, invalid(`direction must be "received" or "sent"`)
	}
	if req.GetState() != "" && !slices.Contains(invitationStates, req.GetState()) {
		return nil, invalid("state must be one of %s", strings.Join(invitationStates, ", "))
	}
	if req.GetSnapshotId() != "" && (!sent || !plainText(req.GetSnapshotId())) {
		return nil, invalid(`snapshot_id is not valid, or used without the direction "sent"`)
	}
	size, after, err := page(req.GetPageSize(), req.GetPageToken())
	if err != nil {
		return nil, err
	}
	// One more than the page tells whether there is another.
	found, err := m.store.ListInvitations(ctx, InvitationFilter{
		UserID: userID, Sent: sent, State: req.GetState(), SnapshotID: req.GetSnapshotId(), After: after, Limit: size + 1,
	}, m.now().UnixMicro())
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateInvitationsResponse{}
	if len(found) > size {
		found = found[:size]
		last := found[size-1]
		resp.NextPageToken = Position{last.CreatedAt, last.ID}.token()
	}
	for _, inv := range found {
		resp.Invitations = append(resp.Invitations, inv.proto(userID))
	}
	return resp, nil
}

// Withdraw withdraws a pending invitation that the user sent.
func (m *Module) Withdraw(ctx context.Context, userID, id string) (*combinev1.AppStateInvitation, error) {
	return m.closeInvitation(ctx, userID, id, InvitationWithdrawn)
}

// Decline declines a pending invitation that the user received.
func (m *Module) Decline(ctx context.Context, userID, id string) (*combinev1.AppStateInvitation, error) {
	return m.closeInvitation(ctx, userID, id, InvitationDeclined)
}

// closeInvitation withdraws or declines a pending invitation.
func (m *Module) closeInvitation(ctx context.Context, userID, id, state string) (*combinev1.AppStateInvitation, error) {
	var inv *Invitation
	err := m.store.Locked(ctx, userID, func(tx Tx) error {
		now := m.now().UnixMicro()
		var err error
		if inv, err = findInvitation(ctx, tx, id, now); err != nil {
			return err
		}
		if state == InvitationWithdrawn && inv.SenderID != userID || state == InvitationDeclined && inv.RecipientID != userID {
			return ErrNotFound
		}
		inv.State = state
		return tx.CloseInvitation(ctx, *inv, now)
	})
	if err != nil {
		return nil, err
	}
	return inv.proto(userID), nil
}

// Accept copies a shared snapshot, files included, into a new slot of the
// recipient. Unless all of that works, the invitation stays pending.
func (m *Module) Accept(ctx context.Context, userID, id string, req *combinev1.AcceptAppStateInvitationRequest) (*combinev1.AppStateSlot, error) {
	key := req.GetIdempotencyKey()
	if !validKey(key) {
		return nil, errInvalidKey
	}
	label := strings.TrimSpace(req.GetLabel())
	if label != "" {
		var err error
		if label, err = checkLabel(label); err != nil {
			return nil, err
		}
	}
	// One at a time, so that copies in progress cannot fill the disk.
	done, err := m.alone(ctx, "accept/"+userID)
	if err != nil {
		return nil, err
	}
	defer done()

	inv, accepted, err := m.openInvitation(ctx, m.store, userID, id, key, label)
	if err != nil {
		return nil, err
	}
	if accepted != nil {
		return accepted.proto(), nil
	}
	// This and the space are checked again below. Checking them first saves the
	// copy.
	if err := m.mayUse(ctx, userID, inv.ProjectID, inv.AppID, inv.DestinationDigest); err != nil {
		return nil, err
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	if err := m.store.Locked(ctx, userID, func(tx Tx) error {
		return m.checkSpace(ctx, tx, limits, userID, inv.Size, 0, true, m.now())
	}); err != nil {
		return nil, err
	}

	// Copying can take a while, so it happens before the transaction.
	files, err := m.copyShared(ctx, inv)
	defer func() {
		for _, temp := range files {
			_ = m.files.Discard(temp) // gone once it is moved
		}
	}()
	if errors.Is(err, fs.ErrNotExist) {
		// Withdrawn and deleted meanwhile, or damaged.
		if _, _, gone := m.openInvitation(ctx, m.store, userID, id, key, label); gone != nil {
			return nil, gone
		}
	}
	if err != nil {
		return nil, fmt.Errorf("copy a shared snapshot: %w", err)
	}
	// A row is saved before its file is stored, like for a write.
	shas := make([]string, 0, len(files))
	for sha := range files {
		shas = append(shas, sha)
	}
	if err := m.store.Locked(ctx, userID, func(tx Tx) error { return tx.InsertObjects(ctx, userID, shas) }); err != nil {
		return nil, err
	}

	var created *Slot
	// The sender's lock keeps the snapshot from being deleted or withdrawn.
	err = m.store.LockedBoth(ctx, inv.SenderID, userID, func(tx Tx) error {
		now := m.now()
		inv, accepted, err := m.openInvitation(ctx, tx, userID, id, key, label)
		if err != nil {
			return err
		}
		if accepted != nil {
			created = accepted
			return nil
		}
		if err := m.mayUse(ctx, userID, inv.ProjectID, inv.AppID, inv.DestinationDigest); err != nil {
			return err
		}
		if err := m.checkSpace(ctx, tx, limits, userID, inv.Size, 0, true, now); err != nil {
			return err
		}
		n, err := tx.CountObjects(ctx, userID, shas)
		if err != nil {
			return err
		}
		if n != len(shas) {
			return errStorage // cleaned up this moment; another try works
		}
		to := Slot{
			UserID: userID, ProjectID: inv.ProjectID, AppID: inv.AppID, Digest: inv.DestinationDigest, Label: label,
			OriginDigest: inv.SourceDigest, SharedByID: inv.SenderID, SharedByName: inv.SenderName,
		}
		if to.Label == "" {
			to.Label = inv.Label
		}
		if created, err = copySnapshot(ctx, tx, inv.SnapshotID, inv.Size, to, now); err != nil {
			return err
		}
		inv.State, inv.AcceptKey, inv.AcceptLabel, inv.AcceptedSlotID = InvitationAccepted, key, label, created.ID
		if err := tx.CloseInvitation(ctx, *inv, now.UnixMicro()); err != nil {
			return err
		}
		for sha, temp := range files {
			if err := m.files.Keep(temp, ObjectName(userID, sha)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		m.deleteUnused(ctx, userID)
		return nil, err
	}
	return created.proto(), nil
}

// openInvitation returns an invitation that the recipient can accept now, or the
// slot if this is a retry of accepting it.
func (m *Module) openInvitation(ctx context.Context, q Reader, userID, id, key, label string) (*Invitation, *Slot, error) {
	inv, err := findInvitation(ctx, q, id, m.now().UnixMicro())
	if err != nil {
		return nil, nil, err
	}
	if inv.RecipientID != userID {
		return nil, nil, ErrNotFound
	}
	usedFor, usedLabel, err := q.AcceptedWith(ctx, userID, key)
	if err != nil {
		return nil, nil, err
	}
	if usedFor != "" && (usedFor != id || usedLabel != label) {
		return nil, nil, &Error{Code: CodeKeyReused, Message: "the idempotency key was used to accept something else"}
	}
	if usedFor != "" {
		s, err := q.Slot(ctx, userID, inv.AcceptedSlotID)
		return nil, s, err
	}
	if inv.State != InvitationPending {
		return nil, nil, ErrInvitationClosed
	}
	// The snapshot must still be the sender's.
	if _, _, err := ownSnapshot(ctx, q, inv.SenderID, inv.SnapshotID); err != nil {
		if errors.Is(err, ErrNotFound) {
			err = ErrInvitationClosed
		}
		return nil, nil, err
	}
	// The recipient deleted everything since they were invited.
	if label == "" && inv.Label == "" {
		return nil, nil, invalid("label is required, because the invitation has none any more")
	}
	return inv, nil, nil
}

// copyShared copies the distinct files of a shared snapshot, and verifies them.
// It returns where they are by SHA-256, also with an error.
func (m *Module) copyShared(ctx context.Context, inv *Invitation) (map[string]string, error) {
	copies := make(map[string]string)
	snap, err := m.store.SnapshotByID(ctx, inv.SnapshotID)
	if errors.Is(err, ErrNotFound) {
		return copies, fs.ErrNotExist
	}
	if err != nil {
		return copies, err
	}
	for _, f := range snap.Files {
		if copies[f.SHA256] != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return copies, err
		}
		temp, err := m.copyFile(inv.SenderID, f)
		if err != nil {
			return copies, err
		}
		copies[f.SHA256] = temp
	}
	return copies, nil
}

func (m *Module) copyFile(ownerID string, f File) (string, error) {
	src, err := m.files.Open(ObjectName(ownerID, f.SHA256))
	if err != nil {
		return "", err
	}
	defer src.Close()
	temp, err := m.files.Receive(f.SHA256, checked(f.SHA256, f.Size, src))
	var damaged *Error
	if errors.As(err, &damaged) {
		// Not the fault of the caller, who must not see it as one.
		return "", errors.New("a stored file is damaged: " + damaged.Message)
	}
	return temp, err
}

// proto shows an invitation to its sender or its recipient.
func (i *Invitation) proto(viewerID string) *combinev1.AppStateInvitation {
	out := &combinev1.AppStateInvitation{
		Id:               i.ID,
		Sender:           &combinev1.AppStateUser{UserId: i.SenderID, DisplayName: i.SenderName},
		Recipient:        &combinev1.AppStateUser{UserId: i.RecipientID, DisplayName: i.RecipientName},
		Label:            i.Label,
		SourceBuild:      &combinev1.AppStateBuild{ProjectId: i.ProjectID, AppId: i.AppID, BundleDigest: i.SourceDigest},
		DestinationBuild: &combinev1.AppStateBuild{ProjectId: i.ProjectID, AppId: i.AppID, BundleDigest: i.DestinationDigest},
		Size:             i.Size,
		State:            i.State,
		CreatedAt:        timestamppb.New(time.UnixMicro(i.CreatedAt)),
		ExpiresAt:        timestamppb.New(time.UnixMicro(i.ExpiresAt)),
	}
	if viewerID == i.SenderID {
		out.SnapshotId = i.SnapshotID
	}
	return out
}
