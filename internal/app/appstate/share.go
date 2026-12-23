package appstate

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Codes of workfort/combine/v1/app_state.proto for forks and invitations.
const (
	codeWrongApp         = "wrong_app"
	codeInvitationClosed = "invitation_closed"
)

// maxRecipients limits one share.
const maxRecipients = 50

var (
	errWrongApp         = &apiError{http.StatusUnprocessableEntity, codeWrongApp, "the destination build is of another project or app"}
	errInvitationClosed = &apiError{http.StatusConflict, codeInvitationClosed, "the invitation was already accepted, declined or withdrawn, or has expired"}
)

// mayUse returns errNotFound if the user may not use the build.
func (m *Module) mayUse(ctx context.Context, userID, projectID, appID, digest string) error {
	if m.access == nil {
		return errNotFound
	}
	ok, err := m.access.MayUse(ctx, userID, projectID, appID, digest)
	if err != nil {
		return fmt.Errorf("check access to a build: %w", err)
	}
	if !ok {
		return errNotFound
	}
	return nil
}

// destination returns the digest of the build that a copy of the slot's
// snapshot is for.
func destination(from *slot, build *combinev1.AppStateBuild) (string, error) {
	if err := checkBuild("destination", build); err != nil {
		return "", err
	}
	if build.GetProjectId() != from.projectID || build.GetAppId() != from.appID {
		return "", errWrongApp
	}
	return build.GetBundleDigest(), nil
}

// fork copies one of the user's snapshots, a conflict included, into a new slot.
// The copy uses the same stored files.
func (m *Module) fork(ctx context.Context, userID, snapshotID string, req *combinev1.ForkAppStateSnapshotRequest) (*combinev1.AppStateSlot, error) {
	label, err := checkLabel(req.GetLabel())
	if err != nil {
		return nil, err
	}
	from, _, err := m.store.ownSnapshot(ctx, m.store.db, userID, snapshotID)
	if err != nil {
		return nil, err
	}
	digest, err := destination(from, req.GetDestination())
	if err != nil {
		return nil, err
	}
	if err := m.mayUse(ctx, userID, from.projectID, from.appID, digest); err != nil {
		return nil, err
	}
	if m.storage.problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	var created *slot
	err = m.store.locked(ctx, userID, func(tx tx) error {
		now := m.now()
		// Again, because it may be gone by now.
		from, size, err := m.store.ownSnapshot(ctx, tx, userID, snapshotID)
		if err != nil {
			return err
		}
		if err := m.checkSpace(ctx, tx, limits, userID, size, 0, true, now); err != nil {
			return err
		}
		created, err = tx.copySnapshot(ctx, snapshotID, size, slot{
			userID: userID, projectID: from.projectID, appID: from.appID, digest: digest, label: label,
			originSlotID: from.id, originDigest: from.digest, sharedByID: from.sharedByID, sharedByName: from.sharedByName,
		}, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return created.proto(), nil
}

// share invites people to copy one of the user's snapshots. Whoever still has a
// pending invitation to it for the same build gets that one renewed.
func (m *Module) share(ctx context.Context, userID, snapshotID string, req *combinev1.ShareAppStateSnapshotRequest) ([]*combinev1.AppStateInvitation, error) {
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
	from, _, err := m.store.ownSnapshot(ctx, m.store.db, userID, snapshotID)
	if err != nil {
		return nil, err
	}
	digest := from.digest
	if req.GetDestination() != nil {
		if digest, err = destination(from, req.GetDestination()); err != nil {
			return nil, err
		}
	}
	// The sender too, or the answer would tell whether a build exists.
	for _, id := range append([]string{userID}, recipients...) {
		if err := m.mayUse(ctx, id, from.projectID, from.appID, digest); err != nil {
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
	err = m.store.locked(ctx, userID, func(tx tx) error {
		from, size, err := m.store.ownSnapshot(ctx, tx, userID, snapshotID)
		if err != nil {
			return err
		}
		for _, id := range recipients {
			inv, err := tx.invite(ctx, invitation{
				id: uuid.NewString(), snapshotID: snapshotID,
				senderID: userID, senderName: names[userID], recipientID: id, recipientName: names[id],
				label: from.label, projectID: from.projectID, appID: from.appID, sourceDigest: from.digest, destinationDigest: digest,
				size: size, state: invitationPending, createdAt: now.UnixMicro(), expiresAt: expires.UnixMicro(),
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

func (m *Module) listInvitations(ctx context.Context, userID string, req *combinev1.ListAppStateInvitationsRequest) (*combinev1.ListAppStateInvitationsResponse, error) {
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
	found, err := m.store.listInvitations(ctx, invitationFilter{
		userID: userID, sent: sent, state: req.GetState(), snapshotID: req.GetSnapshotId(), after: after, limit: size + 1,
	}, m.now().UnixMicro())
	if err != nil {
		return nil, err
	}
	resp := &combinev1.ListAppStateInvitationsResponse{}
	if len(found) > size {
		found = found[:size]
		last := found[size-1]
		resp.NextPageToken = pagePosition{last.createdAt, last.id}.token()
	}
	for _, inv := range found {
		resp.Invitations = append(resp.Invitations, inv.proto(userID))
	}
	return resp, nil
}

// closeInvitation withdraws or declines a pending invitation.
func (m *Module) closeInvitation(ctx context.Context, userID, id, state string) (*combinev1.AppStateInvitation, error) {
	var inv *invitation
	err := m.store.locked(ctx, userID, func(tx tx) error {
		now := m.now().UnixMicro()
		var err error
		if inv, err = m.store.invitation(ctx, tx, id, now); err != nil {
			return err
		}
		if state == invitationWithdrawn && inv.senderID != userID || state == invitationDeclined && inv.recipientID != userID {
			return errNotFound
		}
		inv.state = state
		return tx.closeInvitation(ctx, *inv, now)
	})
	if err != nil {
		return nil, err
	}
	return inv.proto(userID), nil
}

// accept copies a shared snapshot, files included, into a new slot of the
// recipient. Unless all of that works, the invitation stays pending.
func (m *Module) accept(ctx context.Context, userID, id string, req *combinev1.AcceptAppStateInvitationRequest) (*combinev1.AppStateSlot, error) {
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

	inv, accepted, err := m.openInvitation(ctx, m.store.db, userID, id, key, label)
	if err != nil {
		return nil, err
	}
	if accepted != nil {
		return accepted.proto(), nil
	}
	// This and the space are checked again below. Checking them first saves the
	// copy.
	if err := m.mayUse(ctx, userID, inv.projectID, inv.appID, inv.destinationDigest); err != nil {
		return nil, err
	}
	if m.storage.problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	if err := m.store.locked(ctx, userID, func(tx tx) error {
		return m.checkSpace(ctx, tx, limits, userID, inv.size, 0, true, m.now())
	}); err != nil {
		return nil, err
	}

	// Copying can take a while, so it happens before the transaction.
	files, err := m.copyShared(ctx, inv)
	defer func() {
		for _, temp := range files {
			_ = os.Remove(temp) // gone once it is moved
		}
	}()
	if errors.Is(err, fs.ErrNotExist) {
		// Withdrawn and deleted meanwhile, or damaged.
		if _, _, gone := m.openInvitation(ctx, m.store.db, userID, id, key, label); gone != nil {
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
	if err := m.store.locked(ctx, userID, func(tx tx) error { return tx.insertObjects(ctx, userID, shas) }); err != nil {
		return nil, err
	}

	var created *slot
	// The sender's lock keeps the snapshot from being deleted or withdrawn.
	err = m.store.lockedBoth(ctx, inv.senderID, userID, func(tx tx) error {
		now := m.now()
		inv, accepted, err := m.openInvitation(ctx, tx, userID, id, key, label)
		if err != nil {
			return err
		}
		if accepted != nil {
			created = accepted
			return nil
		}
		if err := m.mayUse(ctx, userID, inv.projectID, inv.appID, inv.destinationDigest); err != nil {
			return err
		}
		if err := m.checkSpace(ctx, tx, limits, userID, inv.size, 0, true, now); err != nil {
			return err
		}
		n, err := tx.countObjects(ctx, userID, shas)
		if err != nil {
			return err
		}
		if n != len(shas) {
			return errStorage // cleaned up this moment; another try works
		}
		to := slot{
			userID: userID, projectID: inv.projectID, appID: inv.appID, digest: inv.destinationDigest, label: label,
			originDigest: inv.sourceDigest, sharedByID: inv.senderID, sharedByName: inv.senderName,
		}
		if to.label == "" {
			to.label = inv.label
		}
		if created, err = tx.copySnapshot(ctx, inv.snapshotID, inv.size, to, now); err != nil {
			return err
		}
		inv.state, inv.acceptKey, inv.acceptLabel, inv.acceptedSlotID = invitationAccepted, key, label, created.id
		if err := tx.closeInvitation(ctx, *inv, now.UnixMicro()); err != nil {
			return err
		}
		for sha, temp := range files {
			if err := m.storage.keep(temp, m.storage.objectPath(userID, sha)); err != nil {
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
func (m *Module) openInvitation(ctx context.Context, q rowQuerier, userID, id, key, label string) (*invitation, *slot, error) {
	inv, err := m.store.invitation(ctx, q, id, m.now().UnixMicro())
	if err != nil {
		return nil, nil, err
	}
	if inv.recipientID != userID {
		return nil, nil, errNotFound
	}
	usedFor, usedLabel, err := m.store.acceptedWith(ctx, q, userID, key)
	if err != nil {
		return nil, nil, err
	}
	if usedFor != "" && (usedFor != id || usedLabel != label) {
		return nil, nil, &apiError{http.StatusConflict, codeKeyReused, "the idempotency key was used to accept something else"}
	}
	if usedFor != "" {
		s, err := m.store.slot(ctx, q, userID, inv.acceptedSlotID)
		return nil, s, err
	}
	if inv.state != invitationPending {
		return nil, nil, errInvitationClosed
	}
	// The snapshot must still be the sender's.
	if _, _, err := m.store.ownSnapshot(ctx, q, inv.senderID, inv.snapshotID); err != nil {
		if errors.Is(err, errNotFound) {
			err = errInvitationClosed
		}
		return nil, nil, err
	}
	// The recipient deleted everything since they were invited.
	if label == "" && inv.label == "" {
		return nil, nil, invalid("label is required, because the invitation has none any more")
	}
	return inv, nil, nil
}

// copyShared copies the distinct files of a shared snapshot, and verifies them.
// It returns where they are by SHA-256, also with an error.
func (m *Module) copyShared(ctx context.Context, inv *invitation) (map[string]string, error) {
	copies := make(map[string]string)
	snap, err := m.store.snapshot(ctx, m.store.db, `s.id = ?`, inv.snapshotID)
	if errors.Is(err, errNotFound) {
		return copies, fs.ErrNotExist
	}
	if err != nil {
		return copies, err
	}
	for _, f := range snap.files {
		if copies[f.sha256] != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return copies, err
		}
		temp, err := m.copyFile(inv.senderID, f)
		if err != nil {
			return copies, err
		}
		copies[f.sha256] = temp
	}
	return copies, nil
}

func (m *Module) copyFile(ownerID string, f file) (string, error) {
	src, err := os.Open(m.storage.objectPath(ownerID, f.sha256))
	if err != nil {
		return "", err
	}
	defer src.Close()
	temp, err := m.storage.receive(f.sha256, f.size, src)
	var damaged *apiError
	if errors.As(err, &damaged) {
		// Not the fault of the caller, who must not see it as one.
		return "", errors.New("a stored file is damaged: " + damaged.message)
	}
	return temp, err
}

// proto shows an invitation to its sender or its recipient.
func (i *invitation) proto(viewerID string) *combinev1.AppStateInvitation {
	out := &combinev1.AppStateInvitation{
		Id:               i.id,
		Sender:           &combinev1.AppStateUser{UserId: i.senderID, DisplayName: i.senderName},
		Recipient:        &combinev1.AppStateUser{UserId: i.recipientID, DisplayName: i.recipientName},
		Label:            i.label,
		SourceBuild:      &combinev1.AppStateBuild{ProjectId: i.projectID, AppId: i.appID, BundleDigest: i.sourceDigest},
		DestinationBuild: &combinev1.AppStateBuild{ProjectId: i.projectID, AppId: i.appID, BundleDigest: i.destinationDigest},
		Size:             i.size,
		State:            i.state,
		CreatedAt:        timestamppb.New(time.UnixMicro(i.createdAt)),
		ExpiresAt:        timestamppb.New(time.UnixMicro(i.expiresAt)),
	}
	if viewerID == i.senderID {
		out.SnapshotId = i.snapshotID
	}
	return out
}
