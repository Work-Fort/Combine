package database

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// reader reads with the connections of a store, or in a transaction.
type reader struct {
	q        rowQuerier
	postgres bool
}

// tx implements appstate.Tx and appstate.ImportTx.
type tx struct {
	reader
	tx *sql.Tx
}

var (
	_ appstate.Tx       = tx{}
	_ appstate.ImportTx = tx{}
)

// Locked runs fn in a transaction that no other change to the user's contents
// overlaps, so that files on disk can change with it.
func (s *Store) Locked(ctx context.Context, userID string, fn func(tx appstate.Tx) error) error {
	return s.LockedBoth(ctx, userID, userID, fn)
}

// LockedBoth is locked for the contents of two users.
func (s *Store) LockedBoth(ctx context.Context, a, b string, fn func(tx appstate.Tx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer sqlTx.Rollback() //nolint: errcheck // no effect after the commit
	t := tx{reader{sqlTx, s.postgres}, sqlTx}
	// In order, so that two cannot wait for each other.
	for _, userID := range slices.Compact([]string{min(a, b), max(a, b)}) {
		if err := t.lock(ctx, "app_state:"+userID); err != nil {
			return err
		}
	}
	if err := fn(t); err != nil {
		return err
	}
	return sqlTx.Commit()
}

// lock keeps other transactions that take the same lock waiting until this one
// ends. SQLite has one writer at a time anyway.
func (t tx) lock(ctx context.Context, name string) error {
	if !t.postgres {
		return nil
	}
	if _, err := t.exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, name); err != nil {
		return fmt.Errorf("lock app state: %w", err)
	}
	return nil
}

// LockTotal implements appstate.Tx.
func (t tx) LockTotal(ctx context.Context) error { return t.lock(ctx, "app_state_total") }

// exec returns the number of rows it changed.
func (t tx) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := t.tx.ExecContext(ctx, t.bind(query), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Slot returns ErrNotFound for a slot of someone else.
func (r reader) Slot(ctx context.Context, userID, slotID string) (*appstate.Slot, error) {
	var sl appstate.Slot
	err := scanSlot(&sl, r.q.QueryRowContext(ctx, r.bind(`SELECT `+slotColumns+` FROM app_state_slots WHERE id = ? AND user_id = ?`), slotID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, appstate.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read slot: %w", err)
	}
	return &sl, nil
}

// SnapshotByID returns that of anyone.
func (r reader) SnapshotByID(ctx context.Context, id string) (*appstate.Snapshot, error) {
	return r.snapshot(ctx, `s.id = ?`, id)
}

// snapshot returns ErrNotFound if there is none.
func (r reader) snapshot(ctx context.Context, where string, args ...any) (*appstate.Snapshot, error) {
	snaps, err := r.snapshots(ctx, `app_state_snapshots`, ` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 {
		return nil, appstate.ErrNotFound
	}
	return &snaps[0], nil
}

// snapshots reads snapshots, s, with their files in one query, so that a slot
// deleted meanwhile cannot make one look empty. If there can be several, rest
// must keep the rows of each together.
func (r reader) snapshots(ctx context.Context, from, rest string, args ...any) ([]appstate.Snapshot, error) {
	rows, err := r.q.QueryContext(ctx, r.bind(`SELECT s.id, s.slot_id, s.revision, s.base_revision, s.created_at, f.path, f.sha256, f.size
		FROM `+from+` s LEFT JOIN app_state_snapshot_files f ON f.snapshot_id = s.id`+rest), args...)
	if err != nil {
		return nil, fmt.Errorf("read snapshots: %w", err)
	}
	defer rows.Close()
	var snaps []appstate.Snapshot
	for rows.Next() {
		var next appstate.Snapshot
		var path, sha sql.NullString
		var size sql.NullInt64
		if err := rows.Scan(&next.ID, &next.SlotID, &next.Revision, &next.BaseRevision, &next.CreatedAt, &path, &sha, &size); err != nil {
			return nil, fmt.Errorf("read snapshots: %w", err)
		}
		if len(snaps) == 0 || snaps[len(snaps)-1].ID != next.ID {
			snaps = append(snaps, next)
		}
		if path.Valid {
			last := &snaps[len(snaps)-1]
			last.Files = append(last.Files, appstate.File{Path: path.String, SHA256: sha.String, Size: size.Int64})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read snapshots: %w", err)
	}
	// By bytes, which the collation of a database may not do.
	for _, snap := range snaps {
		slices.SortFunc(snap.Files, func(a, b appstate.File) int { return cmp.Compare(a.Path, b.Path) })
	}
	return snaps, nil
}

// CurrentSnapshot implements appstate.Store and its Tx.
func (s *Store) CurrentSnapshot(ctx context.Context, slotID string) (*appstate.Snapshot, error) {
	return s.snapshot(ctx, `s.slot_id = ? AND s.revision = (SELECT current_revision FROM app_state_slots WHERE id = s.slot_id)`, slotID)
}

// FileSize returns ErrNotFound unless a snapshot of the slot has the content.
// Conflicts do not count: only the user can get at them.
func (s *Store) FileSize(ctx context.Context, slotID, snapshotID, sha string) (int64, error) {
	var size int64
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT f.size FROM app_state_snapshot_files f JOIN app_state_snapshots s ON s.id = f.snapshot_id
		WHERE s.id = ? AND s.slot_id = ? AND s.revision > 0 AND f.sha256 = ? LIMIT 1`), snapshotID, slotID, sha).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, appstate.ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("find file: %w", err)
	}
	return size, nil
}

// write returns nil if there is none.
func (r reader) write(ctx context.Context, where string, args ...any) (*appstate.Write, error) {
	var w appstate.Write
	err := r.q.QueryRowContext(ctx, r.bind(`SELECT id, user_id, slot_id, idempotency_key, fingerprint, expected_revision, state, snapshot_id,
		size, result_revision, created_at, finished_at, expires_at FROM app_state_writes WHERE `+where), args...).
		Scan(&w.ID, &w.UserID, &w.SlotID, &w.Key, &w.Fingerprint, &w.ExpectedRevision, &w.State, &w.SnapshotID,
			&w.Size, &w.ResultRevision, &w.CreatedAt, &w.FinishedAt, &w.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read write: %w", err)
	}
	return &w, nil
}

// SlotWrite returns ErrNotFound unless the slot has the write and it has not
// expired.
func (r reader) SlotWrite(ctx context.Context, slotID, writeID string, now int64) (*appstate.Write, error) {
	w, err := r.write(ctx, `id = ? AND slot_id = ? AND expires_at > ?`, writeID, slotID, now)
	if err == nil && w == nil {
		err = appstate.ErrNotFound
	}
	return w, err
}

// WriteByKey returns nil if there is none.
func (t tx) WriteByKey(ctx context.Context, userID, key string) (*appstate.Write, error) {
	return t.write(ctx, `user_id = ? AND idempotency_key = ?`, userID, key)
}

// InsertWrite marks the contents as present that the slot already has.
func (t tx) InsertWrite(ctx context.Context, w appstate.Write, files []appstate.File) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_writes (id, user_id, slot_id, idempotency_key, fingerprint, expected_revision, state, snapshot_id, size, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.UserID, w.SlotID, w.Key, w.Fingerprint, w.ExpectedRevision, w.State, w.SnapshotID, w.Size, w.CreatedAt, w.ExpiresAt); err != nil {
		return fmt.Errorf("insert write: %w", err)
	}
	for _, f := range files {
		if err := t.InsertObjects(ctx, w.UserID, []string{f.SHA256}); err != nil {
			return err
		}
		if _, err := t.exec(ctx, `INSERT INTO app_state_write_files (write_id, path, user_id, sha256, size, present) VALUES (?, ?, ?, ?, ?, 0)`,
			w.ID, f.Path, w.UserID, f.SHA256, f.Size); err != nil {
			return fmt.Errorf("insert file of a write: %w", err)
		}
	}
	// With the same size: another one was declared wrongly, and is refused when
	// the file is sent.
	if _, err := t.exec(ctx, `UPDATE app_state_write_files SET present = 1 WHERE write_id = ? AND EXISTS (
		SELECT 1 FROM app_state_snapshot_files f JOIN app_state_snapshots s ON s.id = f.snapshot_id
		WHERE s.slot_id = ? AND f.user_id = app_state_write_files.user_id
			AND f.sha256 = app_state_write_files.sha256 AND f.size = app_state_write_files.size)`, w.ID, w.SlotID); err != nil {
		return fmt.Errorf("find files of the slot: %w", err)
	}
	return nil
}

// Contents implements appstate.Store and its Tx.
func (r reader) Contents(ctx context.Context, writeID string) ([]appstate.Content, error) {
	rows, err := r.q.QueryContext(ctx, r.bind(`SELECT sha256, size, MIN(present) FROM app_state_write_files
		WHERE write_id = ? GROUP BY sha256, size ORDER BY sha256`), writeID)
	if err != nil {
		return nil, fmt.Errorf("list files of a write: %w", err)
	}
	defer rows.Close()
	var out []appstate.Content
	for rows.Next() {
		var c appstate.Content
		var present int
		if err := rows.Scan(&c.SHA256, &c.Size, &present); err != nil {
			return nil, fmt.Errorf("list files of a write: %w", err)
		}
		c.Present = present == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetPresent implements appstate.Store and its Tx.
func (t tx) SetPresent(ctx context.Context, writeID, sha string, present bool) error {
	value := 0
	if present {
		value = 1
	}
	if _, err := t.exec(ctx, `UPDATE app_state_write_files SET present = ? WHERE write_id = ? AND sha256 = ?`, value, writeID, sha); err != nil {
		return fmt.Errorf("mark file of a write: %w", err)
	}
	return nil
}

// ExtendWrite implements appstate.Store and its Tx.
func (t tx) ExtendWrite(ctx context.Context, writeID string, expiresAt int64) error {
	if _, err := t.exec(ctx, `UPDATE app_state_writes SET expires_at = ? WHERE id = ?`, expiresAt, writeID); err != nil {
		return fmt.Errorf("extend write: %w", err)
	}
	return nil
}

// DeleteExpiredWrite implements appstate.Tx.
func (t tx) DeleteExpiredWrite(ctx context.Context, writeID string, now int64) error {
	_, err := t.exec(ctx, `DELETE FROM app_state_writes WHERE id = ? AND expires_at <= ?`, writeID, now)
	return err
}

// DeleteWrite drops a write.
func (t tx) DeleteWrite(ctx context.Context, writeID string) error {
	if _, err := t.exec(ctx, `DELETE FROM app_state_writes WHERE id = ?`, writeID); err != nil {
		return fmt.Errorf("delete write: %w", err)
	}
	return nil
}

// FinishWrite keeps the result of a write, and forgets its files.
func (t tx) FinishWrite(ctx context.Context, w appstate.Write) error {
	if _, err := t.exec(ctx, `DELETE FROM app_state_write_files WHERE write_id = ?`, w.ID); err != nil {
		return fmt.Errorf("finish write: %w", err)
	}
	if _, err := t.exec(ctx, `UPDATE app_state_writes SET state = ?, snapshot_id = ?, result_revision = ?, finished_at = ?, expires_at = ? WHERE id = ?`,
		w.State, w.SnapshotID, w.ResultRevision, w.FinishedAt, w.ExpiresAt, w.ID); err != nil {
		return fmt.Errorf("finish write: %w", err)
	}
	return nil
}

// InsertSnapshot keeps the files of a write as a snapshot.
func (t tx) InsertSnapshot(ctx context.Context, writeID string, snap appstate.Snapshot) error {
	if err := t.insertSnapshotRow(ctx, snap); err != nil {
		return err
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshot_files (snapshot_id, path, user_id, sha256, size)
		SELECT ?, path, user_id, sha256, size FROM app_state_write_files WHERE write_id = ?`, snap.ID, writeID); err != nil {
		return fmt.Errorf("insert files of a snapshot: %w", err)
	}
	return nil
}

func (t tx) insertSnapshotRow(ctx context.Context, snap appstate.Snapshot) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshots (id, slot_id, revision, base_revision, created_at, size) VALUES (?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.SlotID, snap.Revision, snap.BaseRevision, snap.CreatedAt, snap.Size); err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

// SwitchSlot makes a snapshot the slot's current one.
func (t tx) SwitchSlot(ctx context.Context, snap appstate.Snapshot) error {
	n, err := t.exec(ctx, `UPDATE app_state_slots SET current_revision = ?, updated_at = ? WHERE id = ? AND current_revision = ?`,
		snap.Revision, snap.CreatedAt, snap.SlotID, snap.BaseRevision)
	if err != nil {
		return fmt.Errorf("switch slot: %w", err)
	}
	if n != 1 {
		return errors.New("switch slot: its revision changed under the lock")
	}
	return nil
}

// OldSnapshots returns what rotation removes from a slot if it keeps the given
// number of its newest snapshots, and the size of that. It never returns a
// conflict, which only the user discards, nor a snapshot with a pending
// invitation. Whatever else must stay has to be left out here.
func (r reader) OldSnapshots(ctx context.Context, slotID string, keep int, now int64) (ids []string, size int64, err error) {
	rows, err := r.q.QueryContext(ctx, r.bind(`SELECT id, size, EXISTS (SELECT 1 FROM app_state_invitations i
			WHERE i.snapshot_id = app_state_snapshots.id AND i.state = 'pending' AND i.expires_at > ?)
		FROM app_state_snapshots WHERE slot_id = ? AND revision > 0 ORDER BY revision DESC`), now, slotID)
	if err != nil {
		return nil, 0, fmt.Errorf("list old snapshots: %w", err)
	}
	defer rows.Close()
	for n := 1; rows.Next(); n++ {
		var id string
		var bytes int64
		var promised bool
		if err := rows.Scan(&id, &bytes, &promised); err != nil {
			return nil, 0, fmt.Errorf("list old snapshots: %w", err)
		}
		if n > keep && !promised {
			ids = append(ids, id)
			size += bytes
		}
	}
	return ids, size, rows.Err()
}

// DeleteSnapshots implements appstate.Store and its Tx.
func (t tx) DeleteSnapshots(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if _, err := t.exec(ctx, `DELETE FROM app_state_snapshots WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete old snapshot: %w", err)
		}
	}
	return nil
}

// Usage returns the size of all snapshots of a user, or of everyone if userID is
// empty, and how much writes in progress add to it. Contents count each time they
// are used, so usage tells nobody what is stored already.
func (r reader) Usage(ctx context.Context, userID string, now int64) (kept, reserved int64, err error) {
	snapshots := `SELECT CAST(COALESCE(SUM(size), 0) AS BIGINT) FROM app_state_snapshots`
	writes := `SELECT CAST(COALESCE(SUM(size), 0) AS BIGINT) FROM app_state_writes WHERE state = 'open' AND expires_at > ?`
	var args []any
	if userID != "" {
		snapshots += ` WHERE slot_id IN (SELECT id FROM app_state_slots WHERE user_id = ?)`
		writes += ` AND user_id = ?`
		args = []any{userID}
	}
	if err := r.q.QueryRowContext(ctx, r.bind(snapshots), args...).Scan(&kept); err != nil {
		return 0, 0, fmt.Errorf("add up snapshots: %w", err)
	}
	if err := r.q.QueryRowContext(ctx, r.bind(writes), append([]any{now}, args...)...).Scan(&reserved); err != nil {
		return 0, 0, fmt.Errorf("add up writes: %w", err)
	}
	return kept, reserved, nil
}

// RecentWrites returns when the slot's last writes began, newest first.
func (r reader) RecentWrites(ctx context.Context, slotID string, after int64, limit int) ([]int64, error) {
	rows, err := r.q.QueryContext(ctx, r.bind(`SELECT created_at FROM app_state_writes WHERE slot_id = ? AND created_at > ?
		ORDER BY created_at DESC LIMIT ?`), slotID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list recent writes: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, fmt.Errorf("list recent writes: %w", err)
		}
		out = append(out, at)
	}
	return out, rows.Err()
}

// ExpiredWrites implements appstate.Store and its Tx.
func (s *Store) ExpiredWrites(ctx context.Context, now int64) ([]appstate.Write, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id, user_id FROM app_state_writes WHERE expires_at <= ?`), now)
	if err != nil {
		return nil, fmt.Errorf("list expired writes: %w", err)
	}
	defer rows.Close()
	var out []appstate.Write
	for rows.Next() {
		var w appstate.Write
		if err := rows.Scan(&w.ID, &w.UserID); err != nil {
			return nil, fmt.Errorf("list expired writes: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// unusedObject matches contents that no snapshot and no open write has.
const unusedObject = ` NOT EXISTS (SELECT 1 FROM app_state_snapshot_files f WHERE f.user_id = o.user_id AND f.sha256 = o.sha256)
	AND NOT EXISTS (SELECT 1 FROM app_state_write_files f WHERE f.user_id = o.user_id AND f.sha256 = o.sha256)`

// UsersWithUnusedObjects implements appstate.Store and its Tx.
func (s *Store) UsersWithUnusedObjects(ctx context.Context) ([]string, error) {
	return s.strings(ctx, `SELECT DISTINCT o.user_id FROM app_state_objects o WHERE`+unusedObject)
}

// UnusedObjects implements appstate.Store and its Tx.
func (t tx) UnusedObjects(ctx context.Context, userID string, limit int) ([]string, error) {
	return t.strings(ctx, `SELECT o.sha256 FROM app_state_objects o WHERE o.user_id = ? AND`+unusedObject+` LIMIT ?`, userID, limit)
}

// DeleteObjects implements appstate.Store and its Tx.
func (t tx) DeleteObjects(ctx context.Context, userID string, shas []string) error {
	args := []any{userID}
	for _, sha := range shas {
		args = append(args, sha)
	}
	if _, err := t.exec(ctx, `DELETE FROM app_state_objects WHERE user_id = ? AND sha256 IN (?`+strings.Repeat(`, ?`, len(shas)-1)+`)`, args...); err != nil {
		return fmt.Errorf("delete objects: %w", err)
	}
	return nil
}

func (r reader) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := r.q.QueryContext(ctx, r.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("read app state: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("read app state: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
