package appstate

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// States of a write.
const (
	writeOpen     = "open"
	writeComplete = "complete"
	writeStale    = "stale"
)

type file struct {
	path, sha256 string
	size         int64
}

type snapshot struct {
	id, slotID             string
	revision, baseRevision int64 // revision is 0 for a conflict
	createdAt              int64 // Unix microseconds
	size                   int64 // of all files; not set when read
	files                  []file
}

type write struct {
	id, userID, slotID string
	key, fingerprint   string
	expectedRevision   int64
	state, snapshotID  string
	size               int64 // of all files
	resultRevision     int64 // the slot's revision when the write finished
	// Unix microseconds
	createdAt, finishedAt, expiresAt int64
}

// content is one distinct content of an open write.
type content struct {
	sha256  string
	size    int64
	present bool
}

type tx struct {
	*sql.Tx
	s *store
}

// locked runs fn in a transaction that no other change to the user's contents
// overlaps, so that files on disk can change with it.
func (s *store) locked(ctx context.Context, userID string, fn func(tx tx) error) error {
	return s.lockedBoth(ctx, userID, userID, fn)
}

// lockedBoth is locked for the contents of two users.
func (s *store) lockedBoth(ctx context.Context, a, b string, fn func(tx tx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer sqlTx.Rollback() //nolint: errcheck // no effect after the commit
	t := tx{sqlTx, s}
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
	if !t.s.postgres {
		return nil
	}
	if _, err := t.exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, name); err != nil {
		return fmt.Errorf("lock app state: %w", err)
	}
	return nil
}

// exec returns the number of rows it changed.
func (t tx) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := t.ExecContext(ctx, t.s.bind(query), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// slot returns errNotFound for a slot of someone else.
func (s *store) slot(ctx context.Context, q rowQuerier, userID, slotID string) (*slot, error) {
	var sl slot
	err := sl.scan(q.QueryRowContext(ctx, s.bind(`SELECT `+slotColumns+` FROM app_state_slots WHERE id = ? AND user_id = ?`), slotID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read slot: %w", err)
	}
	return &sl, nil
}

// snapshot returns errNotFound if there is none.
func (s *store) snapshot(ctx context.Context, q rowQuerier, where string, args ...any) (*snapshot, error) {
	snaps, err := s.snapshots(ctx, q, `app_state_snapshots`, ` WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	if len(snaps) == 0 {
		return nil, errNotFound
	}
	return &snaps[0], nil
}

// snapshots reads snapshots, s, with their files in one query, so that a slot
// deleted meanwhile cannot make one look empty. If there can be several, rest
// must keep the rows of each together.
func (s *store) snapshots(ctx context.Context, q rowQuerier, from, rest string, args ...any) ([]snapshot, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT s.id, s.slot_id, s.revision, s.base_revision, s.created_at, f.path, f.sha256, f.size
		FROM `+from+` s LEFT JOIN app_state_snapshot_files f ON f.snapshot_id = s.id`+rest), args...)
	if err != nil {
		return nil, fmt.Errorf("read snapshots: %w", err)
	}
	defer rows.Close()
	var snaps []snapshot
	for rows.Next() {
		var next snapshot
		var path, sha sql.NullString
		var size sql.NullInt64
		if err := rows.Scan(&next.id, &next.slotID, &next.revision, &next.baseRevision, &next.createdAt, &path, &sha, &size); err != nil {
			return nil, fmt.Errorf("read snapshots: %w", err)
		}
		if len(snaps) == 0 || snaps[len(snaps)-1].id != next.id {
			snaps = append(snaps, next)
		}
		if path.Valid {
			last := &snaps[len(snaps)-1]
			last.files = append(last.files, file{path.String, sha.String, size.Int64})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read snapshots: %w", err)
	}
	// By bytes, which the collation of a database may not do.
	for _, snap := range snaps {
		slices.SortFunc(snap.files, func(a, b file) int { return cmp.Compare(a.path, b.path) })
	}
	return snaps, nil
}

func (s *store) currentSnapshot(ctx context.Context, slotID string) (*snapshot, error) {
	return s.snapshot(ctx, s.db, `s.slot_id = ? AND s.revision = (SELECT current_revision FROM app_state_slots WHERE id = s.slot_id)`, slotID)
}

// fileSize returns errNotFound unless a snapshot of the slot has the content.
// Conflicts do not count: only the user can get at them.
func (s *store) fileSize(ctx context.Context, slotID, snapshotID, sha string) (int64, error) {
	var size int64
	err := s.db.QueryRowContext(ctx, s.bind(`SELECT f.size FROM app_state_snapshot_files f JOIN app_state_snapshots s ON s.id = f.snapshot_id
		WHERE s.id = ? AND s.slot_id = ? AND s.revision > 0 AND f.sha256 = ? LIMIT 1`), snapshotID, slotID, sha).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("find file: %w", err)
	}
	return size, nil
}

// write returns nil if there is none.
func (s *store) write(ctx context.Context, q rowQuerier, where string, args ...any) (*write, error) {
	var w write
	err := q.QueryRowContext(ctx, s.bind(`SELECT id, user_id, slot_id, idempotency_key, fingerprint, expected_revision, state, snapshot_id,
		size, result_revision, created_at, finished_at, expires_at FROM app_state_writes WHERE `+where), args...).
		Scan(&w.id, &w.userID, &w.slotID, &w.key, &w.fingerprint, &w.expectedRevision, &w.state, &w.snapshotID,
			&w.size, &w.resultRevision, &w.createdAt, &w.finishedAt, &w.expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read write: %w", err)
	}
	return &w, nil
}

// slotWrite returns errNotFound unless the slot has the write and it has not
// expired.
func (s *store) slotWrite(ctx context.Context, q rowQuerier, slotID, writeID string, now int64) (*write, error) {
	w, err := s.write(ctx, q, `id = ? AND slot_id = ? AND expires_at > ?`, writeID, slotID, now)
	if err == nil && w == nil {
		err = errNotFound
	}
	return w, err
}

// insertWrite marks the contents as present that the slot already has.
func (t tx) insertWrite(ctx context.Context, w write, files []file) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_writes (id, user_id, slot_id, idempotency_key, fingerprint, expected_revision, state, snapshot_id, size, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.id, w.userID, w.slotID, w.key, w.fingerprint, w.expectedRevision, w.state, w.snapshotID, w.size, w.createdAt, w.expiresAt); err != nil {
		return fmt.Errorf("insert write: %w", err)
	}
	for _, f := range files {
		if err := t.insertObjects(ctx, w.userID, []string{f.sha256}); err != nil {
			return err
		}
		if _, err := t.exec(ctx, `INSERT INTO app_state_write_files (write_id, path, user_id, sha256, size, present) VALUES (?, ?, ?, ?, ?, 0)`,
			w.id, f.path, w.userID, f.sha256, f.size); err != nil {
			return fmt.Errorf("insert file of a write: %w", err)
		}
	}
	// With the same size: another one was declared wrongly, and is refused when
	// the file is sent.
	if _, err := t.exec(ctx, `UPDATE app_state_write_files SET present = 1 WHERE write_id = ? AND EXISTS (
		SELECT 1 FROM app_state_snapshot_files f JOIN app_state_snapshots s ON s.id = f.snapshot_id
		WHERE s.slot_id = ? AND f.user_id = app_state_write_files.user_id
			AND f.sha256 = app_state_write_files.sha256 AND f.size = app_state_write_files.size)`, w.id, w.slotID); err != nil {
		return fmt.Errorf("find files of the slot: %w", err)
	}
	return nil
}

func (s *store) contents(ctx context.Context, q rowQuerier, writeID string) ([]content, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT sha256, size, MIN(present) FROM app_state_write_files
		WHERE write_id = ? GROUP BY sha256, size ORDER BY sha256`), writeID)
	if err != nil {
		return nil, fmt.Errorf("list files of a write: %w", err)
	}
	defer rows.Close()
	var out []content
	for rows.Next() {
		var c content
		var present int
		if err := rows.Scan(&c.sha256, &c.size, &present); err != nil {
			return nil, fmt.Errorf("list files of a write: %w", err)
		}
		c.present = present == 1
		out = append(out, c)
	}
	return out, rows.Err()
}

func (t tx) setPresent(ctx context.Context, writeID, sha string, present bool) error {
	value := 0
	if present {
		value = 1
	}
	if _, err := t.exec(ctx, `UPDATE app_state_write_files SET present = ? WHERE write_id = ? AND sha256 = ?`, value, writeID, sha); err != nil {
		return fmt.Errorf("mark file of a write: %w", err)
	}
	return nil
}

func (t tx) extendWrite(ctx context.Context, writeID string, expiresAt int64) error {
	if _, err := t.exec(ctx, `UPDATE app_state_writes SET expires_at = ? WHERE id = ?`, expiresAt, writeID); err != nil {
		return fmt.Errorf("extend write: %w", err)
	}
	return nil
}

func (t tx) deleteWrite(ctx context.Context, writeID string) error {
	if _, err := t.exec(ctx, `DELETE FROM app_state_writes WHERE id = ?`, writeID); err != nil {
		return fmt.Errorf("delete write: %w", err)
	}
	return nil
}

// finishWrite keeps the result of a write, and forgets its files.
func (t tx) finishWrite(ctx context.Context, writeID, state, snapshotID string, revision int64, now time.Time) error {
	if _, err := t.exec(ctx, `DELETE FROM app_state_write_files WHERE write_id = ?`, writeID); err != nil {
		return fmt.Errorf("finish write: %w", err)
	}
	if _, err := t.exec(ctx, `UPDATE app_state_writes SET state = ?, snapshot_id = ?, result_revision = ?, finished_at = ?, expires_at = ? WHERE id = ?`,
		state, snapshotID, revision, now.UnixMicro(), now.Add(resultTTL).UnixMicro(), writeID); err != nil {
		return fmt.Errorf("finish write: %w", err)
	}
	return nil
}

// insertSnapshot keeps the files of a write as a snapshot.
func (t tx) insertSnapshot(ctx context.Context, writeID string, snap snapshot) error {
	if err := t.insertSnapshotRow(ctx, snap); err != nil {
		return err
	}
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshot_files (snapshot_id, path, user_id, sha256, size)
		SELECT ?, path, user_id, sha256, size FROM app_state_write_files WHERE write_id = ?`, snap.id, writeID); err != nil {
		return fmt.Errorf("insert files of a snapshot: %w", err)
	}
	return nil
}

func (t tx) insertSnapshotRow(ctx context.Context, snap snapshot) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_snapshots (id, slot_id, revision, base_revision, created_at, size) VALUES (?, ?, ?, ?, ?, ?)`,
		snap.id, snap.slotID, snap.revision, snap.baseRevision, snap.createdAt, snap.size); err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

// switchSlot makes a snapshot the slot's current one.
func (t tx) switchSlot(ctx context.Context, snap snapshot) error {
	n, err := t.exec(ctx, `UPDATE app_state_slots SET current_revision = ?, updated_at = ? WHERE id = ? AND current_revision = ?`,
		snap.revision, snap.createdAt, snap.slotID, snap.baseRevision)
	if err != nil {
		return fmt.Errorf("switch slot: %w", err)
	}
	if n != 1 {
		return errors.New("switch slot: its revision changed under the lock")
	}
	return nil
}

// oldSnapshots returns what rotation removes from a slot if it keeps the given
// number of its newest snapshots, and the size of that. It never returns a
// conflict, which only the user discards, nor a snapshot with a pending
// invitation. Whatever else must stay has to be left out here.
func (s *store) oldSnapshots(ctx context.Context, q rowQuerier, slotID string, keep int, now int64) (ids []string, size int64, err error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT id, size, EXISTS (SELECT 1 FROM app_state_invitations i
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

func (t tx) deleteSnapshots(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if _, err := t.exec(ctx, `DELETE FROM app_state_snapshots WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete old snapshot: %w", err)
		}
	}
	return nil
}

// usage returns the size of all snapshots of a user, or of everyone if userID is
// empty, and how much writes in progress add to it. Contents count each time they
// are used, so usage tells nobody what is stored already.
func (s *store) usage(ctx context.Context, q rowQuerier, userID string, now int64) (kept, reserved int64, err error) {
	snapshots := `SELECT CAST(COALESCE(SUM(size), 0) AS BIGINT) FROM app_state_snapshots`
	writes := `SELECT CAST(COALESCE(SUM(size), 0) AS BIGINT) FROM app_state_writes WHERE state = 'open' AND expires_at > ?`
	var args []any
	if userID != "" {
		snapshots += ` WHERE slot_id IN (SELECT id FROM app_state_slots WHERE user_id = ?)`
		writes += ` AND user_id = ?`
		args = []any{userID}
	}
	if err := q.QueryRowContext(ctx, s.bind(snapshots), args...).Scan(&kept); err != nil {
		return 0, 0, fmt.Errorf("add up snapshots: %w", err)
	}
	if err := q.QueryRowContext(ctx, s.bind(writes), append([]any{now}, args...)...).Scan(&reserved); err != nil {
		return 0, 0, fmt.Errorf("add up writes: %w", err)
	}
	return kept, reserved, nil
}

// recentWrites returns when the slot's last writes began, newest first.
func (s *store) recentWrites(ctx context.Context, q rowQuerier, slotID string, after int64, limit int) ([]int64, error) {
	rows, err := q.QueryContext(ctx, s.bind(`SELECT created_at FROM app_state_writes WHERE slot_id = ? AND created_at > ?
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

func (s *store) expiredWrites(ctx context.Context, now int64) ([]write, error) {
	rows, err := s.db.QueryContext(ctx, s.bind(`SELECT id, user_id FROM app_state_writes WHERE expires_at <= ?`), now)
	if err != nil {
		return nil, fmt.Errorf("list expired writes: %w", err)
	}
	defer rows.Close()
	var out []write
	for rows.Next() {
		var w write
		if err := rows.Scan(&w.id, &w.userID); err != nil {
			return nil, fmt.Errorf("list expired writes: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// unusedObject matches contents that no snapshot and no open write has.
const unusedObject = ` NOT EXISTS (SELECT 1 FROM app_state_snapshot_files f WHERE f.user_id = o.user_id AND f.sha256 = o.sha256)
	AND NOT EXISTS (SELECT 1 FROM app_state_write_files f WHERE f.user_id = o.user_id AND f.sha256 = o.sha256)`

func (s *store) usersWithUnusedObjects(ctx context.Context) ([]string, error) {
	return s.strings(ctx, s.db, `SELECT DISTINCT o.user_id FROM app_state_objects o WHERE`+unusedObject)
}

func (t tx) unusedObjects(ctx context.Context, userID string, limit int) ([]string, error) {
	return t.s.strings(ctx, t, `SELECT o.sha256 FROM app_state_objects o WHERE o.user_id = ? AND`+unusedObject+` LIMIT ?`, userID, limit)
}

func (t tx) deleteObjects(ctx context.Context, userID string, shas []string) error {
	args := []any{userID}
	for _, sha := range shas {
		args = append(args, sha)
	}
	if _, err := t.exec(ctx, `DELETE FROM app_state_objects WHERE user_id = ? AND sha256 IN (?`+strings.Repeat(`, ?`, len(shas)-1)+`)`, args...); err != nil {
		return fmt.Errorf("delete objects: %w", err)
	}
	return nil
}

func (s *store) strings(ctx context.Context, q rowQuerier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, s.bind(query), args...)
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
