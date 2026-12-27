package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Maintain sets the service up if that failed before, and does the regular
// work: it reports this server, reads the key file again, ends what expired,
// repeats changes that weren't confirmed, and moves tokens to the active key.
func (s *Service) Maintain(ctx context.Context) {
	s.mu.Lock()
	err := s.refresh(ctx)
	s.ready = err == nil && !s.closed
	s.note(err)
	s.mu.Unlock()
	if err != nil {
		return
	}

	live, err := s.opts.Store.ListLiveForgeCredentials(ctx)
	if err != nil {
		s.opts.Logger.Warn("listing forge credentials failed", "err", err)
		return
	}
	for _, c := range live {
		var err error
		var b domain.CredentialChange
		switch {
		case !c.ExpiresAt.IsZero() && !s.opts.now().Before(c.ExpiresAt):
			err = s.End(ctx, c.ID, "expired")
		case c.Blocked != "":
			if json.Unmarshal([]byte(c.Blocked), &b) != nil || b.Kind != domain.CredentialChangeNarrow {
				b = domain.CredentialChange{Kind: domain.CredentialChangeEnd, Reason: b.Reason}
			}
			err = s.take(ctx, &domain.CredentialChange{Kind: b.Kind, Credential: c.ID, Actions: b.Actions, Repositories: b.Repositories, Reason: b.Reason})
		default:
			err = s.reencrypt(ctx, c)
		}
		if err != nil {
			s.opts.Logger.Warn("maintaining a forge credential failed", "credential", c.ID, "err", err)
		}
	}
}

// refresh is setup, or its lighter form when the service is ready. Callers hold mu.
func (s *Service) refresh(ctx context.Context) error {
	if s.closed {
		return off("the server stops")
	}
	if !s.ready {
		return s.setup(ctx)
	}
	keys, err := readKeyring(s.opts.Files)
	if err != nil {
		return off("the key file can't be used: %w", err)
	}
	s.keys = keys
	if err := s.report(ctx, s.mark.ID(), keys.Versions()); err != nil {
		return err
	}
	return s.fresh(ctx, func(tx domain.Store, st *domain.ForgeCredentialState) error {
		if err := checkKey(ctx, tx, st, keys); err != nil {
			return err
		}
		return s.endOldWork(ctx, tx)
	})
}

// endOldWork closes running work that this process doesn't run: it belongs to a
// server that stopped, or its end couldn't be recorded.
func (s *Service) endOldWork(ctx context.Context, tx domain.Store) error {
	work, err := tx.ListOpenCredentialWork(ctx, "")
	if err != nil {
		return err
	}
	for _, w := range work {
		if w.State != domain.CredentialWorkRunning || s.uses[w.ID] != nil {
			continue
		}
		if err := s.finish(ctx, tx, w, domain.CredentialWorkCancelled, "the server stopped"); err != nil {
			return err
		}
		if w.Session == s.session {
			continue
		}
		c, err := tx.LockForgeCredential(ctx, w.Credential)
		if err != nil {
			return err
		}
		// The fetch of an import ended with the server, so its token goes now.
		if c.Purpose == domain.CredentialImport && c.State == domain.CredentialActive {
			c.ExpiresAt = s.opts.now()
			if err := tx.UpdateForgeCredential(ctx, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) reencrypt(ctx context.Context, seen *domain.ForgeCredential) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checked(ctx, func(tx domain.Store, st *domain.ForgeCredentialState) error {
		if seen.Secret.KeyVersion == st.ActiveKey {
			return nil
		}
		c, err := tx.LockForgeCredential(ctx, seen.ID)
		if err != nil || c.State == domain.CredentialEnded || c.Secret.KeyVersion == st.ActiveKey {
			return err
		}
		plain, err := s.keys.open(c.Secret, credentialAAD(c))
		if err != nil {
			return err
		}
		if c.Secret, err = s.keys.seal(st.ActiveKey, plain, credentialAAD(c)); err != nil {
			return err
		}
		return tx.UpdateForgeCredential(ctx, c)
	})
}

// Status is what an administrator sees of the keys.
type Status struct {
	Generation int64
	ActiveKey  int64
	// Tokens counts the values per key version, the check value included.
	Tokens   map[int64]int64
	Replicas []*domain.CredentialReplica
	// Removable are versions that a server has and nothing needs any more.
	Removable []int64
}

// ReadStatus reads the state of the keys from the database.
func ReadStatus(ctx context.Context, store domain.Store) (*Status, error) {
	var out *Status
	err := store.Transaction(ctx, func(tx domain.Store) (err error) {
		out, err = readStatus(ctx, tx, time.Now())
		return err
	})
	return out, err
}

func readStatus(ctx context.Context, tx domain.Store, now time.Time) (*Status, error) {
	st, err := tx.LockForgeCredentialState(ctx)
	if err != nil {
		return nil, err
	}
	out := &Status{Generation: st.Generation, ActiveKey: st.ActiveKey}
	if out.Tokens, err = tx.CountForgeCredentialKeys(ctx); err != nil {
		return nil, err
	}
	if st.KeyCheck.KeyVersion != 0 {
		out.Tokens[st.KeyCheck.KeyVersion]++
	}
	replicas, err := tx.ListCredentialReplicas(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range replicas {
		if now.Sub(r.Seen) >= replicaTimeout {
			continue
		}
		out.Replicas = append(out.Replicas, r)
		for _, v := range r.KeyVersions {
			// Writers read the active version in the transaction that writes.
			if v != st.ActiveKey && out.Tokens[v] == 0 && !slices.Contains(out.Removable, v) {
				out.Removable = append(out.Removable, v)
			}
		}
	}
	return out, nil
}

// SwitchKey makes version the active key. It refuses while a running server
// lacks it, and if none runs, because then nobody can tell.
func SwitchKey(ctx context.Context, store domain.Store, version int64) error {
	return switchKey(ctx, store, version, time.Now())
}

func switchKey(ctx context.Context, store domain.Store, version int64, now time.Time) error {
	return store.Transaction(ctx, func(tx domain.Store) error {
		status, err := readStatus(ctx, tx, now)
		if err != nil {
			return err
		}
		if status.ActiveKey == 0 {
			return errors.New("there is no active key yet: start Combine with a key file first")
		}
		if len(status.Replicas) == 0 {
			return errors.New("no running server reports its keys: start Combine first")
		}
		for _, r := range status.Replicas {
			if !slices.Contains(r.KeyVersions, version) {
				return fmt.Errorf("a running server lacks key version %d: add it to the key file of every server and wait a minute", version)
			}
		}
		st, err := tx.LockForgeCredentialState(ctx)
		if err != nil {
			return err
		}
		st.ActiveKey = version
		return tx.SaveForgeCredentialState(ctx, st)
	})
}

// Recover is the only way to a new generation: it ends every credential and
// cancels all their work, then makes the mark and the database match. It is a
// required step of every restore, and makes the first mark. It works only while
// Combine is stopped, and can run again after a crash.
func Recover(ctx context.Context, store domain.Store, files domain.CredentialFiles) error {
	mark, err := files.OpenMark()
	if errors.Is(err, domain.ErrCredentialMarkHeld) {
		return fmt.Errorf("%w: stop Combine first", err)
	}
	if err != nil {
		return err
	}
	return errors.Join(recoverMark(ctx, store, mark, time.Now(), "recovery after a restore"), mark.Close())
}

func recoverMark(ctx context.Context, store domain.Store, mark domain.CredentialMark, now time.Time, reason string) error {
	m, err := mark.Read()
	if err != nil && !errors.Is(err, domain.ErrNoCredentialMark) && !errors.Is(err, domain.ErrCredentialMarkDamaged) {
		return err
	}
	ch := &domain.CredentialChange{ID: uuid.NewString(), Kind: domain.CredentialChangeRecovery, Reason: reason, Generation: m.Generation}
	if m.Pending != nil {
		ch.Generation = max(ch.Generation, m.Pending.Generation)
	}
	if err := store.Transaction(ctx, func(tx domain.Store) error {
		st, err := tx.LockForgeCredentialState(ctx)
		if err != nil {
			return err
		}
		ch.Generation = max(ch.Generation, st.Generation) + 1
		replicas, err := tx.ListCredentialReplicas(ctx)
		if err != nil {
			return err
		}
		for _, r := range replicas {
			// A server that crashed with this same mark can't be running.
			if r.ID != mark.ID() && now.Sub(r.Seen) < replicaTimeout {
				return errors.New("a server that uses this database ran in the last minutes: stop it and try again")
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := mark.Write(domain.CredentialMarkState{Generation: m.Generation, Current: m.Current, Pending: ch}); err != nil {
		return err
	}
	if err := store.Transaction(ctx, func(tx domain.Store) error {
		if _, err := tx.LockForgeCredentialState(ctx); err != nil {
			return err
		}
		if err := tx.EndAllForgeCredentials(ctx, reason, now); err != nil {
			return err
		}
		// Without tokens no key is needed. The next start takes the newest one.
		return tx.SaveForgeCredentialState(ctx, &domain.ForgeCredentialState{Generation: ch.Generation, ChangeID: ch.ID})
	}); err != nil {
		return err
	}
	return mark.Write(domain.CredentialMarkState{Generation: ch.Generation, Current: ch.ID})
}
