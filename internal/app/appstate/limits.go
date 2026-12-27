package appstate

import (
	"context"
	"fmt"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// Limits are settings of the operator. They are read for every write, so a
// change applies at once. A lower limit deletes nothing by itself.
type Limits struct {
	// SnapshotFiles and SnapshotBytes limit one snapshot. Files over
	// MaxFileBytes are refused in any case.
	SnapshotFiles int
	SnapshotBytes int64
	// UserBytes limits each user, and TotalBytes all users together. Both count
	// every snapshot in full, also where contents are stored once.
	UserBytes, TotalBytes int64
	// SlotWritesPerMinute limits how often a slot can be written.
	SlotWritesPerMinute int
	// KeepSnapshots is how many snapshots a slot keeps, conflicts not counted.
	// It must be at least 1, for the current one.
	KeepSnapshots int
	// InvitationTTL is how long an invitation can be accepted, unless its sender
	// asks for less.
	InvitationTTL time.Duration
}

// MaxFileBytes is the most that a file can have, whatever the limits are.
const MaxFileBytes = 1 << 30

const rateWindow = time.Minute

func staleError(snapshotID string, currentRevision int64) error {
	return &Error{
		Code:     CodeStaleRevision,
		Message:  "the write did not start from the slot's current revision; it was kept as a conflict, and the current snapshot did not change",
		Conflict: &combinev1.AppStateConflict{SnapshotId: snapshotID, CurrentRevision: currentRevision},
	}
}

// Neither message says how much is used: an app must not learn about the user's
// other slots, nor a user about other users.
var (
	errUserFull = &Error{
		Code:    CodeOverQuota,
		Message: "not saved: this would go over the user's storage limit for app state; deleting some of it makes room",
	}
	errTotalFull = &Error{
		Code:    CodeOverQuota,
		Message: "not saved: the server is out of space for app state; deleting your own app state may not help",
	}
)

// Usage returns the bytes of all snapshots, plus those that writes in progress
// reserve.
func (m *Module) Usage(ctx context.Context) (int64, error) {
	kept, reserved, err := m.store.Usage(ctx, "", m.now().UnixMicro())
	return kept + reserved, err
}

// Budget returns the bytes that the app state of all users together may have.
func (m *Module) Budget(ctx context.Context) (int64, error) {
	l, err := m.limits(ctx)
	return l.TotalBytes, err
}

// checkRate refuses a new write to a slot that had too many of them.
func (m *Module) checkRate(ctx context.Context, tx Tx, l Limits, slotID string, now time.Time) error {
	times, err := tx.RecentWrites(ctx, slotID, now.Add(-rateWindow).UnixMicro(), l.SlotWritesPerMinute)
	if err != nil || len(times) < l.SlotWritesPerMinute {
		return err
	}
	wait := time.UnixMicro(times[len(times)-1]).Add(rateWindow).Sub(now)
	return &Error{
		Code:              CodeTooManyRequests,
		Message:           fmt.Sprintf("a slot can be written %d times a minute; try again later", l.SlotWritesPerMinute),
		RetryAfterSeconds: int32(max(1, (wait+time.Second-1)/time.Second)),
	}
}

// checkSpace refuses size more bytes, after freed bytes are gone, if they do not
// fit. withOpen also counts what writes in progress reserve. It keeps other
// users' checks waiting until the end of the transaction.
func (m *Module) checkSpace(ctx context.Context, tx Tx, l Limits, userID string, size, freed int64, withOpen bool, now time.Time) error {
	check := func(userID string, limit int64, full error) error {
		used, reserved, err := tx.Usage(ctx, userID, now.UnixMicro())
		if err != nil {
			return err
		}
		if withOpen {
			used += reserved
		}
		if used-freed+size > limit {
			return full
		}
		return nil
	}
	if err := check(userID, l.UserBytes, errUserFull); err != nil {
		return err
	}
	// Always after the lock of the user, so that two cannot wait for each other.
	if err := tx.LockTotal(ctx); err != nil {
		return err
	}
	return check("", l.TotalBytes, errTotalFull)
}
