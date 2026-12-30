package appstate

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"iter"
	"strconv"
	"strings"
	"time"
)

// Times in the types below are Unix microseconds.

// Slot is a slot of one user.
type Slot struct {
	ID, UserID               string
	ProjectID, AppID, Digest string
	Label                    string
	Revision                 int64
	Conflicts                int32
	CreatedAt, UpdatedAt     int64

	// Of a copy; empty otherwise.
	OriginSlotID, OriginDigest string
	SharedByID, SharedByName   string
}

// File is a file of a snapshot.
type File struct {
	Path, SHA256 string
	Size         int64
}

// Snapshot is a saved state of a slot, or a conflict.
type Snapshot struct {
	ID, SlotID             string
	Revision, BaseRevision int64 // Revision is 0 for a conflict
	CreatedAt              int64
	Size                   int64 // of all files; not set when read
	Files                  []File
}

// States of a write.
const (
	WriteOpen     = "open"
	WriteComplete = "complete"
	WriteStale    = "stale"
)

// Write is a write in progress, or the result of one.
type Write struct {
	ID, UserID, SlotID string
	Key, Fingerprint   string
	ExpectedRevision   int64
	State, SnapshotID  string
	Size               int64 // of all files
	ResultRevision     int64 // the slot's revision when the write finished

	CreatedAt, FinishedAt, ExpiresAt int64
}

// Content is one distinct content of an open write.
type Content struct {
	SHA256  string
	Size    int64
	Present bool
}

// States of an invitation. Expired is never stored.
const (
	InvitationPending   = "pending"
	InvitationAccepted  = "accepted"
	InvitationDeclined  = "declined"
	InvitationWithdrawn = "withdrawn"
	InvitationExpired   = "expired"
)

var invitationStates = []string{InvitationPending, InvitationAccepted, InvitationDeclined, InvitationWithdrawn, InvitationExpired}

// Invitation lets its recipient copy a snapshot of its sender.
type Invitation struct {
	ID, SnapshotID                  string
	SenderID, SenderName            string
	RecipientID, RecipientName      string
	Label                           string
	ProjectID, AppID                string
	SourceDigest, DestinationDigest string
	Size                            int64
	State                           string
	CreatedAt, ExpiresAt            int64

	// Set when it is accepted.
	AcceptKey, AcceptLabel, AcceptedSlotID string
}

// SlotFilter selects slots of one user. Empty fields match everything.
type SlotFilter struct {
	UserID                   string
	ProjectID, AppID, Digest string
	LabelQuery               string // lower case
	Conflicts                bool   // only slots with a conflict
	After                    *Position
	Limit                    int
}

// SnapshotFilter selects snapshots of one slot. The caller must check whose it is.
type SnapshotFilter struct {
	SlotID    string
	Conflicts bool // only conflicts
	After     *Position
	Limit     int
}

// InvitationFilter selects what one user sent or received. Empty fields match
// everything.
type InvitationFilter struct {
	UserID            string
	Sent              bool
	State, SnapshotID string
	After             *Position
	Limit             int
}

// Position is the last entry of a page.
type Position struct {
	At int64 // when it was updated or created, whichever the list is sorted by
	ID string
}

func (p Position) token() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.At, 10) + " " + p.ID))
}

// parsePageToken returns nil for the first page.
func parsePageToken(token string) (*Position, error) {
	if token == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, err
	}
	at, id, ok := strings.Cut(string(raw), " ")
	if !ok || !plainText(id) {
		return nil, errors.New("malformed page token")
	}
	updatedAt, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return nil, err
	}
	return &Position{updatedAt, id}, nil
}

// Reader reads what is saved, inside or outside of a transaction. What isn't there
// is ErrNotFound.
type Reader interface {
	// Slot returns ErrNotFound for a slot of someone else.
	Slot(ctx context.Context, userID, slotID string) (*Slot, error)
	// SnapshotByID returns that of anyone: the caller must check whose it is.
	SnapshotByID(ctx context.Context, id string) (*Snapshot, error)
	// OwnSnapshot returns the slot and the size of a user's snapshot.
	OwnSnapshot(ctx context.Context, userID, snapshotID string) (*Slot, int64, error)
	// SlotWrite returns ErrNotFound unless the slot has the write and it has not
	// expired.
	SlotWrite(ctx context.Context, slotID, writeID string, now int64) (*Write, error)
	Contents(ctx context.Context, writeID string) ([]Content, error)
	// Invitation returns that of anyone: the caller must check whose it is.
	Invitation(ctx context.Context, id string, now int64) (*Invitation, error)
	// AcceptedWith returns the invitation that a user accepted with a key, or "",
	// and the label they asked for.
	AcceptedWith(ctx context.Context, userID, key string) (id, label string, err error)
	// Usage returns the size of all snapshots of a user, or of everyone if userID
	// is empty, and how much writes in progress add to it. Contents count each
	// time they are used, so usage tells nobody what is stored already.
	Usage(ctx context.Context, userID string, now int64) (kept, reserved int64, err error)
}

// Store keeps everything but the contents of files.
type Store interface {
	Reader
	Archive

	// Locked runs fn in a transaction that no other change to the user's contents
	// overlaps, so that stored files can change with it.
	Locked(ctx context.Context, userID string, fn func(tx Tx) error) error
	// LockedBoth is Locked for the contents of two users.
	LockedBoth(ctx context.Context, a, b string, fn func(tx Tx) error) error

	InsertSlot(ctx context.Context, s Slot) error
	RenameSlot(ctx context.Context, userID, slotID, label string, now int64) (*Slot, error)
	// ListSlots returns the last updated slots first.
	ListSlots(ctx context.Context, f SlotFilter) ([]Slot, error)
	// ListSnapshots returns the newest first.
	ListSnapshots(ctx context.Context, f SnapshotFilter) ([]Snapshot, error)
	// ListInvitations returns the newest first.
	ListInvitations(ctx context.Context, f InvitationFilter, now int64) ([]Invitation, error)
	CurrentSnapshot(ctx context.Context, slotID string) (*Snapshot, error)
	// FileSize returns ErrNotFound unless a snapshot of the slot has the content.
	// Conflicts do not count: only the user can get at them.
	FileSize(ctx context.Context, slotID, snapshotID, sha256 string) (int64, error)

	// ExpiredWrites sets only the IDs of the writes and of their users.
	ExpiredWrites(ctx context.Context, now int64) ([]Write, error)
	UsersWithUnusedObjects(ctx context.Context) ([]string, error)
	// EachObjectUse calls fn with each content and each app whose snapshots have it,
	// and once with those that neither a snapshot nor an open write has. All uses of
	// a content follow each other, and all are of the same moment. fn must not use
	// the store.
	EachObjectUse(ctx context.Context, now int64, fn func(ObjectUse) error) error
	// Deletions returns when each deleted slot was deleted, by ID.
	Deletions(ctx context.Context) (map[string]int64, error)
	// UsersWithDeletedSlots returns whose slots are there though they were deleted.
	UsersWithDeletedSlots(ctx context.Context) ([]string, error)
	Close() error
}

// Tx is a transaction of a Store.
type Tx interface {
	Reader

	// LockTotal keeps other transactions that call it waiting until this one ends.
	LockTotal(ctx context.Context) error

	// DeleteSlots deletes one slot of a user, or all if slotID is empty, and
	// records it. It withdraws the invitations to them. For all, it also clears the
	// labels on the user's invitations. It returns the IDs of the slots.
	DeleteSlots(ctx context.Context, userID, slotID string, now int64) ([]string, error)
	InsertDeletion(ctx context.Context, slotID string, at int64) error
	// DeletedSlots returns the user's slots that are there though they were deleted.
	DeletedSlots(ctx context.Context, userID string) ([]string, error)
	// SwitchSlot makes a snapshot the slot's current one.
	SwitchSlot(ctx context.Context, s Snapshot) error

	// WriteByKey returns nil if there is none.
	WriteByKey(ctx context.Context, userID, key string) (*Write, error)
	// InsertWrite marks the contents as present that the slot already has.
	InsertWrite(ctx context.Context, w Write, files []File) error
	SetPresent(ctx context.Context, writeID, sha256 string, present bool) error
	ExtendWrite(ctx context.Context, writeID string, expiresAt int64) error
	// FinishWrite keeps the result of a write, which w has, and forgets its files.
	FinishWrite(ctx context.Context, w Write) error
	DeleteWrite(ctx context.Context, writeID string) error
	// DeleteExpiredWrite leaves a write that was extended meanwhile.
	DeleteExpiredWrite(ctx context.Context, writeID string, now int64) error
	// RecentWrites returns when the slot's last writes began, newest first.
	RecentWrites(ctx context.Context, slotID string, after int64, limit int) ([]int64, error)

	// InsertSnapshot keeps the files of a write as a snapshot.
	InsertSnapshot(ctx context.Context, writeID string, s Snapshot) error
	// CopySnapshot saves a new slot, and as its snapshot a copy of the files of
	// another one. The owner of the slot must have the contents already.
	CopySnapshot(ctx context.Context, fromID string, to Slot, s Snapshot) error
	// OldSnapshots returns what rotation removes from a slot if it keeps the given
	// number of its newest snapshots, and the size of that. It never returns a
	// conflict, which only the user discards, nor a snapshot with a pending
	// invitation.
	OldSnapshots(ctx context.Context, slotID string, keep int, now int64) (ids []string, size int64, err error)
	DeleteSnapshots(ctx context.Context, ids []string) error
	// DeleteConflict returns ErrNotFound unless the user has the snapshot and it is
	// a conflict.
	DeleteConflict(ctx context.Context, userID, snapshotID string) error

	// Invite saves an invitation. If the same one is still pending, it gets the
	// new expiry instead, and a label if its own was cleared.
	Invite(ctx context.Context, i Invitation) (*Invitation, error)
	// CloseInvitation saves the new state of i, or returns ErrInvitationClosed if
	// it is not pending any more. Only one of two that race gets through.
	CloseInvitation(ctx context.Context, i Invitation, now int64) error
	// WithdrawDeleted withdraws the user's pending invitations to snapshots that
	// are gone. Call it after deleting any that may have been shared.
	WithdrawDeleted(ctx context.Context, userID string, now int64) error

	// InsertObjects saves which contents are stored for a user.
	InsertObjects(ctx context.Context, userID string, shas []string) error
	// CountObjects returns how many of the contents are saved for the user.
	CountObjects(ctx context.Context, userID string, shas []string) (int, error)
	// UnusedObjects returns contents that no snapshot and no open write has.
	UnusedObjects(ctx context.Context, userID string, limit int) ([]string, error)
	DeleteObjects(ctx context.Context, userID string, shas []string) error
}

// Object is a content that is saved for a user.
type Object struct {
	UserID, SHA256 string
	Kept           bool // a snapshot has it
}

// ObjectUse is a content of a user that an app has in a snapshot. ProjectID, AppID and
// Size are not set if nothing uses the content any more.
type ObjectUse struct {
	UserID, SHA256   string
	ProjectID, AppID string
	Size             int64
}

// Archive is what an export and an import need of a Store.
type Archive interface {
	// Version is that of the tables.
	Version(ctx context.Context) (int64, error)
	// Tables names all tables, each after those it refers to.
	Tables() []string
	// Empty reports whether there is nothing but deletions.
	Empty(ctx context.Context) (bool, error)
	Objects(ctx context.Context) ([]Object, error)
	// ExportRows calls fn with each row of a table: strings and int64 by column.
	ExportRows(ctx context.Context, table string, fn func(row map[string]any) error) error
	// Import runs fn in a transaction.
	Import(ctx context.Context, fn func(tx ImportTx) error) error
}

// ImportTx is the transaction of an import.
type ImportTx interface {
	// InsertRows adds rows as ExportRows returns them, until one comes with an
	// error. It returns their number. Deletions may be there already.
	InsertRows(ctx context.Context, table string, rows iter.Seq2[map[string]any, error]) (int, error)
	// SnapshotObjects returns the distinct contents of all snapshots.
	SnapshotObjects(ctx context.Context) ([]ObjectSize, error)
}

// ObjectSize is a content of a user with its size.
type ObjectSize struct {
	UserID, SHA256 string
	Size           int64
}

// Files keeps the contents of files, and a second record of what was deleted. A
// content is named as ObjectName does.
type Files interface {
	// Problem says in plain words why nothing can be stored, or returns "". It may
	// repeat an answer for some seconds.
	Problem() string
	// Check is Problem without repeating an answer, and has the cause.
	Check() (problem string, err error)

	// Has reports whether a content is really there, with that size.
	Has(object string, size int64) (bool, error)
	// Size returns fs.ErrNotExist if a content is not there.
	Size(object string) (int64, error)
	// Open returns fs.ErrNotExist if a content is not there.
	Open(object string) (io.ReadSeekCloser, error)
	// Receive stores body outside of the contents, and returns a name for Keep or
	// Discard. If body returns an error, it returns that one and keeps nothing.
	Receive(sha256 string, body io.Reader) (temp string, err error)
	// Keep makes a received file a content, in one step.
	Keep(temp, object string) error
	// Discard removes a received file. It is an error if it was kept.
	Discard(temp string) error
	// Remove ignores contents that are not there.
	Remove(objects []string) error
	// RemoveStale removes received files that were last written longer ago.
	RemoveStale(age time.Duration) error
	// Objects returns the sizes of all contents, by name.
	Objects() (map[string]int64, error)

	// Records returns when each deleted slot was deleted, by ID, and the number of
	// records that are not valid, such as one that a crash cut off.
	Records() (records map[string]int64, damaged int, err error)
	AppendRecords(records map[string]int64) error

	// Lock keeps commands that need the files for themselves (exclusive) apart
	// from servers, until it is closed. If it can't, it returns ErrInUse.
	Lock(exclusive bool) (io.Closer, error)
}
