package appstate

import (
	"context"
	"errors"
)

// DeleteSlot deletes a slot with all that belongs to it. Grants for it and
// uploads to it are refused from then on, because each checks the slot again.
func (m *Module) DeleteSlot(ctx context.Context, userID, slotID string) error {
	if !plainText(slotID) || slotID == "" {
		return ErrNotFound
	}
	n, err := m.deleteSlots(ctx, userID, slotID)
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
}

// DeleteAll deletes every slot of a user, and the labels on their invitations,
// also on those they received. It also finishes an earlier call that
// broke off before all files were gone.
func (m *Module) DeleteAll(ctx context.Context, userID string) error {
	_, err := m.deleteSlots(ctx, userID, "")
	return err
}

// deleteSlots deletes one slot of a user, or all if slotID is empty. The slots
// go in one step; files that are left after a crash are deleted by sweep.
func (m *Module) deleteSlots(ctx context.Context, userID, slotID string) (int, error) {
	var ids []string
	now := m.now()
	if err := m.store.Locked(ctx, userID, func(tx Tx) (err error) {
		ids, err = tx.DeleteSlots(ctx, userID, slotID, now.UnixMicro())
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

// recordDeletions adds records to the file. The database has them already, so
// after a failure sweep adds what is missing.
func (m *Module) recordDeletions(records map[string]int64) {
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if err := m.files.AppendRecords(records); err != nil {
		m.recordsBehind = true
		m.logger.Error("failed to add to the file of app state deletions; trying again later", "err", err)
	}
}

// Prepare must succeed before anything is served. It applies all known deletions,
// which a restored backup may lack. Without the storage folder they are not all
// known, so it fails with errStorage and is tried again with each request.
func (m *Module) Prepare(ctx context.Context) error {
	if m.prepared.Load() {
		return nil
	}
	m.recordsMu.Lock()
	defer m.recordsMu.Unlock()
	if m.prepared.Load() {
		return nil
	}
	if m.lock == nil {
		lock, err := m.files.Lock(false)
		if errors.Is(err, ErrInUse) {
			return err
		}
		if err != nil {
			return errors.Join(errStorage, err)
		}
		m.lock = lock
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
	inFile, damaged, err := m.files.Records()
	if err != nil {
		return errors.Join(errStorage, err)
	}
	if damaged > 0 {
		m.logger.Warn("the file of app state deletions has lines that are not valid", "lines", damaged)
	}
	inTable, err := m.store.Deletions(ctx)
	if err != nil {
		return err
	}
	if err := m.store.Locked(ctx, "", func(tx Tx) error {
		for id, at := range inFile {
			if _, ok := inTable[id]; !ok {
				if err := tx.InsertDeletion(ctx, id, at); err != nil {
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
	if err := m.files.AppendRecords(inTable); err != nil {
		m.recordsBehind = true
		m.logger.Error("failed to add to the file of app state deletions; trying again later", "err", err)
	}

	users, err := m.store.UsersWithDeletedSlots(ctx)
	if err != nil {
		return err
	}
	for _, userID := range users {
		n := 0
		if err := m.store.Locked(ctx, userID, func(tx Tx) error {
			ids, err := tx.DeletedSlots(ctx, userID)
			for _, id := range ids {
				if _, err := tx.DeleteSlots(ctx, userID, id, m.now().UnixMicro()); err != nil {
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
