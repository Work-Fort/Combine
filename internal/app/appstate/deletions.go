package appstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// recordsFile has a line with the time and ID of each deleted slot. It repeats
// the table app_state_deletions, because a database that was restored from a
// backup does not know what was deleted since.
const recordsFile = "deletions"

// errInUse means that a server, or another command, uses the storage folder.
var errInUse = errors.New("the app state folder is in use by a running server or another command")

// deleteSlot deletes a slot with all that belongs to it. Grants for it and
// uploads to it are refused from then on, because each checks the slot again.
func (m *Module) deleteSlot(ctx context.Context, userID, slotID string) error {
	if !plainText(slotID) || slotID == "" {
		return errNotFound
	}
	n, err := m.deleteSlots(ctx, userID, slotID)
	if err == nil && n == 0 {
		err = errNotFound
	}
	return err
}

// deleteAll deletes every slot of a user, and the labels on their invitations,
// also on those they received. It also finishes an earlier call that
// broke off before all files were gone.
func (m *Module) deleteAll(ctx context.Context, userID string) error {
	_, err := m.deleteSlots(ctx, userID, "")
	return err
}

// deleteSlots deletes one slot of a user, or all if slotID is empty. The slots
// go in one step; files that are left after a crash are deleted by sweep.
func (m *Module) deleteSlots(ctx context.Context, userID, slotID string) (int, error) {
	var ids []string
	now := m.now()
	if err := m.store.locked(ctx, userID, func(tx tx) (err error) {
		ids, err = tx.deleteSlots(ctx, userID, slotID, now.UnixMicro())
		return err
	}); err != nil {
		return 0, err
	}
	if len(ids) > 0 {
		records := make(map[string]int64, len(ids))
		for _, id := range ids {
			records[id] = now.UnixMicro()
		}
		m.recordDeletions(records)
		m.logger.Info("deleted app state at the user's request", "user", userID, "slots", len(ids), "all", slotID == "")
	}
	if len(ids) > 0 || slotID == "" {
		m.deleteUnused(ctx, userID)
	}
	return len(ids), nil
}

// deleteSlots returns the IDs of the slots that it deleted. If slotID is empty,
// it also clears the labels on the user's invitations.
func (t tx) deleteSlots(ctx context.Context, userID, slotID string, now int64) ([]string, error) {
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
	ids, err := t.s.strings(ctx, t, `SELECT id FROM app_state_slots`+where, args...)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	for _, id := range ids {
		if err := t.insertDeletion(ctx, id, now); err != nil {
			return nil, err
		}
	}
	if _, err := t.exec(ctx, `DELETE FROM app_state_slots`+where, args...); err != nil {
		return nil, fmt.Errorf("delete slots: %w", err)
	}
	return ids, t.withdrawDeleted(ctx, userID, now)
}

func (t tx) insertDeletion(ctx context.Context, slotID string, at int64) error {
	if _, err := t.exec(ctx, `INSERT INTO app_state_deletions (slot_id, deleted_at) VALUES (?, ?) ON CONFLICT DO NOTHING`, slotID, at); err != nil {
		return fmt.Errorf("record deletion: %w", err)
	}
	return nil
}

func (s *store) deletions(ctx context.Context) (map[string]int64, error) {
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

// recordDeletions adds records to the file. The database has them already, so
// after a failure sweep adds what is missing.
func (m *Module) recordDeletions(records map[string]int64) {
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if err := m.storage.appendRecords(records); err != nil {
		m.recordsBehind = true
		m.logger.Error("failed to add to the file of app state deletions; trying again later", "err", err)
	}
}

// prepare must succeed before anything is served. It applies all known deletions,
// which a restored backup may lack. Without the storage folder they are not all
// known, so it fails with errStorage and is tried again with each request.
func (m *Module) prepare(ctx context.Context) error {
	if m.prepared.Load() {
		return nil
	}
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if m.prepared.Load() {
		return nil
	}
	if m.folder == nil {
		folder, err := lockFolder(m.storage.dir, syscall.LOCK_SH)
		if errors.Is(err, errInUse) {
			return err
		}
		if err != nil {
			return errors.Join(errStorage, err)
		}
		m.folder = folder
	}
	if err := m.syncRecords(ctx); err != nil {
		return err
	}
	m.prepared.Store(true)
	return nil
}

// syncRecords makes the file and the table of deletions the same, and deletes
// the slots in them that are there again. The caller holds recordsMu.
func (m *Module) syncRecords(ctx context.Context) error {
	inFile, damaged, err := m.storage.readRecords()
	if err != nil {
		return errors.Join(errStorage, err)
	}
	if damaged > 0 {
		m.logger.Warn("the file of app state deletions has lines that are not valid", "lines", damaged)
	}
	inTable, err := m.store.deletions(ctx)
	if err != nil {
		return err
	}
	if err := m.store.locked(ctx, "", func(tx tx) error {
		for id, at := range inFile {
			if _, ok := inTable[id]; !ok {
				if err := tx.insertDeletion(ctx, id, at); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for id := range inFile {
		delete(inTable, id)
	}
	m.recordsBehind = false
	if err := m.storage.appendRecords(inTable); err != nil {
		m.recordsBehind = true
		m.logger.Error("failed to add to the file of app state deletions; trying again later", "err", err)
	}

	users, err := m.store.strings(ctx, m.store.db, `SELECT DISTINCT user_id FROM app_state_slots WHERE id IN (SELECT slot_id FROM app_state_deletions)`)
	if err != nil {
		return err
	}
	for _, userID := range users {
		n := 0
		if err := m.store.locked(ctx, userID, func(tx tx) error {
			ids, err := m.store.strings(ctx, tx, `SELECT id FROM app_state_slots WHERE user_id = ? AND id IN (SELECT slot_id FROM app_state_deletions)`, userID)
			for _, id := range ids {
				if _, err := tx.deleteSlots(ctx, userID, id, m.now().UnixMicro()); err != nil {
					return err
				}
			}
			n = len(ids)
			return err
		}); err != nil {
			return err
		}
		m.logger.Warn("deleted app state again that a restored backup brought back", "user", userID, "slots", n)
		m.deleteUnused(ctx, userID)
	}
	return nil
}

// retryRecords adds to the file what could not be added before.
func (m *Module) retryRecords(ctx context.Context) error {
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if !m.recordsBehind {
		return nil
	}
	return m.syncRecords(ctx)
}

// readRecords also returns the number of lines that are not valid, such as one
// that a crash cut off.
func (s *storage) readRecords() (_ map[string]int64, damaged int, err error) {
	if info, err := os.Stat(s.dir); err != nil || !info.IsDir() {
		return nil, 0, errors.Join(errors.New("the app state folder is missing"), err)
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, recordsFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, err
	}
	records := make(map[string]int64)
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		when, id, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, when)
		if err != nil || !isSlotID(id) {
			damaged++
			continue
		}
		records[id] = at.UnixMicro()
	}
	return records, damaged, nil
}

// appendRecords starts with a line break, in case the last line was cut off.
func (s *storage) appendRecords(records map[string]int64) error {
	if len(records) == 0 {
		return nil
	}
	var b bytes.Buffer
	b.WriteByte('\n')
	for id, at := range records {
		fmt.Fprintf(&b, "%s %s\n", time.UnixMicro(at).UTC().Format(time.RFC3339Nano), id)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, recordsFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncDir(s.dir)
}

// isSlotID accepts what uuid.NewString makes. An ID that was cut off must not
// pass.
func isSlotID(s string) bool {
	return len(s) == 36 && strings.Trim(s, "0123456789abcdef-") == ""
}

// lockFolder keeps commands that need the folder for themselves (LOCK_EX) apart
// from servers (LOCK_SH). Closing the file unlocks it.
func lockFolder(dir string, how int) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err == nil {
		return f, nil
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = errInUse
	} else if how == syscall.LOCK_SH {
		return f, nil // A filesystem without locks must not stop the server.
	}
	return nil, errors.Join(err, f.Close())
}
