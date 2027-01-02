package objectgit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// lacking returns the objects that a commit needs and the repository doesn't have. All of
// them were made during this call.
func (o *objects) lacking(tip OID) ([]addedObject, error) {
	var found []addedObject
	seen := map[OID]bool{}
	next := []OID{tip}
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		a, ok := o.builtin(id)
		if !ok || seen[id] {
			continue // a pack has it, with everything that it needs
		}
		seen[id] = true
		if has, err := o.view.Has(o.ctx, id); err != nil {
			return nil, err
		} else if has {
			continue
		}
		if err := o.mem.grow(seenMemory); err != nil {
			return nil, err
		}
		found = append(found, a)
		if err := links(a.typ, a.data, func(to OID) error { next = append(next, to); return nil }); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// leaseBuffer is a buffer whose memory is charged.
type leaseBuffer struct {
	bytes.Buffer
	mem *lease
}

func (b *leaseBuffer) Write(p []byte) (int, error) {
	// A buffer can be twice as long as what is in it.
	if err := b.mem.grow(2 * int64(len(p))); err != nil {
		return 0, err
	}
	return b.Buffer.Write(p)
}

// madePack is a pack in memory. It is small: what people change by merging.
type madePack struct {
	domain.GitPack
	pack, idx []byte
}

// makePack writes objects into a pack whose keys nobody else uses. Were they the same for
// the same content, cleaning up after a failure could delete the pack of another merge.
func (r *Repository) makePack(o *objects, list []addedObject, pushID string) (*madePack, error) {
	out := &leaseBuffer{mem: o.mem}
	w, err := NewPackWriter(out, uint32(len(list))) //nolint:gosec // they are in memory
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		if _, err := w.WriteObject(a.typ, int64(len(a.data)), bytes.NewReader(a.data)); err != nil {
			return nil, err
		}
	}
	checksum, err := w.Close()
	if err != nil {
		return nil, err
	}
	if err := o.mem.grow(int64(len(list)) * entryMemory); err != nil {
		return nil, err
	}
	p := &madePack{pack: out.Bytes(), idx: w.Index(checksum)}
	p.GitPack = domain.GitPack{
		RepoID: r.id, Generation: r.generation, ID: hex.EncodeToString(checksum[:]),
		Size: int64(len(p.pack)), ObjectCount: int64(len(list)),
	}
	p.PackKey, p.IdxKey = r.s.engine.PackKeys(r.id, r.generation, p.ID+"-"+pushID)
	return p, nil
}

// publish changes refs, together with adding the objects that tip needs to the repository:
// either both happens, or nothing.
func (r *Repository) publish(ctx context.Context, o *objects, tip OID, updates []domain.GitRefUpdate) error {
	list, err := o.lacking(tip)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return r.swap(ctx, updates...)
	}
	pushID := rand.Text()
	p, err := r.makePack(o, list, pushID)
	if err != nil {
		return fmt.Errorf("make git pack: %w", err)
	}
	total := int64(len(p.pack) + len(p.idx))
	// It names the files before they exist, so that they are found after a crash.
	push := &domain.GitPendingPush{
		ID: pushID, RepoID: r.id, Generation: r.generation, ReservationID: "git-" + pushID,
		StagingKeys: []string{p.PackKey, p.IdxKey}, State: domain.GitPushStaging,
	}
	if err := r.s.store.CreateGitPendingPush(ctx, push); err != nil {
		return fmt.Errorf("record git push: %w", err)
	}
	err = r.storeAndSwap(ctx, p, push, total, updates)

	// What follows is needed even if the caller is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer cancel()
	if err != nil && !r.undo(ctx, push, p) {
		return err
	}
	// The merge is done. If this fails, the push stays recorded as committed, with its
	// reservation.
	if r.s.engine.quota.Commit(ctx, push.ReservationID, total) == nil {
		_ = r.s.store.DeleteGitPendingPush(ctx, push.ID)
	}
	return nil
}

func (r *Repository) storeAndSwap(ctx context.Context, p *madePack, push *domain.GitPendingPush, total int64, updates []domain.GitRefUpdate) error {
	e := r.s.engine
	if err := e.quota.Reserve(ctx, push.ReservationID, total); err != nil {
		return fmt.Errorf("reserve quota for git pack: %w", err)
	}
	for _, f := range []struct {
		key  string
		data []byte
	}{{p.PackKey, p.pack}, {p.IdxKey, p.idx}} {
		size := int64(len(f.data))
		err := e.ensure(ctx, f.key, size, func() error {
			_, err := e.store.PutObject(ctx, f.key, bytes.NewReader(f.data), size, domain.PutObjectOptions{CreateOnly: true})
			return err
		})
		if err != nil {
			return fmt.Errorf("store git pack: %w", err)
		}
	}
	return r.s.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.CompareAndSwapRefs(ctx, domain.GitRefChange{RepoID: r.id, Generation: r.generation, Updates: updates}); err != nil {
			return err
		}
		pack := p.GitPack
		err := tx.PublishGitPack(ctx, &pack)
		if errors.Is(err, domain.ErrAlreadyExists) {
			// Another merge made the same objects, under other keys.
			err = tx.QueueObjectDeletions(ctx, r.id, push.StagingKeys)
		}
		if err != nil {
			return err
		}
		done := *push
		done.State, done.StagingKeys = domain.GitPushCommitted, nil
		return tx.UpdateGitPendingPush(ctx, &done, domain.GitPushStaging)
	})
}

// undo cleans up after an error. It returns true if the change was made after all, and only
// the answer got lost. What it can't clean up stays recorded.
func (r *Repository) undo(ctx context.Context, push *domain.GitPendingPush, p *madePack) (committed bool) {
	err := r.s.store.Transaction(ctx, func(tx domain.Store) error {
		failed := *push
		failed.State = domain.GitPushAborted
		// From now on, the change can't be made any more.
		if err := tx.UpdateGitPendingPush(ctx, &failed, domain.GitPushStaging); err != nil {
			return err
		}
		return tx.QueueObjectDeletions(ctx, r.id, []string{p.PackKey, p.IdxKey})
	})
	if errors.Is(err, domain.ErrGitPushStateChanged) {
		now, err := r.s.store.GetGitPendingPush(ctx, push.ID)
		return err == nil && now.State == domain.GitPushCommitted
	}
	if err != nil {
		return false
	}
	if r.s.engine.quota.Release(ctx, push.ReservationID) == nil {
		_ = r.s.store.DeleteGitPendingPush(ctx, push.ID)
	}
	return false
}
