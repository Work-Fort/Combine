// Package credentials keeps the tokens that people give Combine for a forge:
// encrypted in the database, with a key outside of it, and tied to a freshness
// mark so that restoring a backup never brings back access that was taken away.
//
// Everything that uses a token goes through Use or Git. Both check the mark, the
// database and the credential each time.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Errors of the service.
var (
	// ErrOff means that the features are off. The text says why.
	ErrOff = errors.New("storing forge credentials is off")
	// ErrRecoveryNeeded means that the mark and the database don't belong
	// together, as after a restore.
	ErrRecoveryNeeded = errors.New("the database and the freshness mark don't match, run `combine admin credentials recover`")
	// ErrUnusable is the one answer for a credential that can't be used now.
	ErrUnusable = errors.New("the credential can't be used")
	// ErrUnconfirmed means that access is stopped, but it is not certain yet
	// that it stays so. The call must be repeated.
	ErrUnconfirmed = errors.New("the change is not confirmed yet, repeat it")
)

// Limits.
const (
	// MaxImportReservation is how long an import may wait for its start.
	MaxImportReservation = time.Hour
	// importLifetime ends the token of an import that was started and forgotten.
	importLifetime = 24 * time.Hour
	// replicaTimeout is how long a server counts as running without a sign.
	replicaTimeout   = 90 * time.Second
	maintainInterval = 30 * time.Second
	defaultWait      = 10 * time.Second
)

// Options configure a Service.
type Options struct {
	Store domain.Store
	// KeyFile and MarkFile must be outside DataPath. Without them the features
	// are off.
	KeyFile, MarkFile string
	DataPath          string
	// Local lets the service make the key and the first mark, once.
	Local bool
	// Origins is the only origin of each provider, like https://github.com.
	Origins map[string]string
	// Helper is the command that git runs as its credential helper.
	Helper []string
	Logger *log.Logger

	now      func() time.Time
	openMark func(path string) (Mark, error)
	wait     time.Duration
}

// Service stores and uses forge credentials.
type Service struct {
	opts    Options
	session string

	// mu makes each check of the mark and what follows from it one step. Only
	// the process that holds the mark gets here, so a lock in memory is enough.
	mu      sync.Mutex
	mark    Mark
	replica string // the ID this process reported itself with
	keys    *Keyring
	ready   bool
	closed  bool
	uses    map[string]*use // running uses by work ID

	problemMu sync.Mutex
	problem   string
	offErr    error // the reason as an error that wraps ErrOff
}

type use struct {
	work   *domain.CredentialWork
	cancel context.CancelFunc
	done   chan struct{}
}

// Start sets the service up. A missing or wrong key or mark turns the features
// off, which Problem reports; it is no error, and Maintain tries again.
func Start(ctx context.Context, opts Options) *Service {
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.openMark == nil {
		opts.openMark = func(path string) (Mark, error) {
			m, err := OpenFileMark(path)
			if err != nil {
				return nil, err // not a nil *FileMark in the interface
			}
			return m, nil
		}
	}
	if opts.wait == 0 {
		opts.wait = defaultWait
	}
	if opts.Logger == nil {
		opts.Logger = log.Default()
	}
	s := &Service{opts: opts, session: uuid.NewString(), uses: map[string]*use{}}
	s.Maintain(ctx)
	return s
}

// Configured reports whether the key and mark files are set.
func (s *Service) Configured() bool { return s.opts.KeyFile != "" && s.opts.MarkFile != "" }

// Problem says why the features are off, or is empty. It is safe to show.
func (s *Service) Problem() string {
	s.problemMu.Lock()
	defer s.problemMu.Unlock()
	return s.problem
}

func (s *Service) note(err error) {
	if err != nil && !errors.Is(err, ErrOff) {
		// It can name hosts and users, and the health report is public.
		s.opts.Logger.Warn("the database failed for forge credentials", "err", err)
		err = off("the database can't be used")
	}
	text := ""
	if err != nil {
		text = err.Error()
	}
	s.problemMu.Lock()
	changed := s.problem != text
	s.problem, s.offErr = text, err
	s.problemMu.Unlock()
	if changed && text != "" && s.Configured() {
		s.opts.Logger.Warn("forge credentials are off", "reason", text)
	}
}

func off(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrOff}, args...)...)
}

// Run maintains the credentials until ctx ends.
func (s *Service) Run(ctx context.Context) {
	if !s.Configured() {
		return
	}
	t := time.NewTicker(maintainInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Maintain(ctx)
		}
	}
}

// Close stops all uses and gives the mark up.
func (s *Service) Close() error {
	s.mu.Lock()
	s.closed, s.ready = true, false
	mark, replica := s.mark, s.replica
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), s.opts.wait)
	defer cancel()
	if err := s.waitUses(ctx, func(*domain.CredentialWork) bool { return true }); err != nil {
		return err // the mark stays locked until the process ends
	}
	var err error
	if replica != "" {
		err = s.opts.Store.DeleteCredentialReplica(ctx, replica, s.session)
	}
	if mark != nil {
		err = errors.Join(err, mark.Close())
	}
	return err
}

// setup takes the mark and checks the key. Callers hold mu.
func (s *Service) setup(ctx context.Context) error {
	if !s.Configured() {
		return off("no key file and mark file are configured")
	}
	for _, path := range []string{s.opts.KeyFile, s.opts.MarkFile} {
		if inside(path, s.opts.DataPath) {
			return off("the key file and the mark file must be outside the data directory")
		}
	}
	if s.mark == nil {
		mark, err := s.opts.openMark(s.opts.MarkFile)
		if err != nil {
			// Still tell the other server that it isn't alone.
			_ = s.report(ctx, s.session, nil)
			if errors.Is(err, ErrMarkHeld) {
				return off("%w", err)
			}
			return off("the freshness mark can't be reached: %w", pathless(err))
		}
		s.mark = mark
		if s.replica != "" {
			_ = s.opts.Store.DeleteCredentialReplica(ctx, s.replica, s.session)
			s.replica = ""
		}
	}

	keys, err := ReadKeyring(s.opts.KeyFile)
	if s.opts.Local {
		if errors.Is(err, fs.ErrNotExist) {
			if fresh, ferr := s.neverUsed(ctx); ferr != nil {
				return ferr
			} else if fresh {
				if err = CreateKeyFile(s.opts.KeyFile, 1); err == nil {
					keys, err = ReadKeyring(s.opts.KeyFile)
				}
			}
		}
		if _, merr := s.mark.Read(); err == nil && errors.Is(merr, ErrNoMark) {
			if fresh, ferr := s.neverUsed(ctx); ferr == nil && fresh {
				if err := recoverMark(ctx, s.opts.Store, s.mark, s.opts.now(), "first setup"); err != nil {
					return off("the first freshness mark can't be made: %w", pathless(err))
				}
			}
		}
	}
	if err != nil {
		return off("the key file can't be used: %w", pathless(err))
	}
	s.keys = keys
	if err := s.report(ctx, s.mark.ID(), keys.Versions()); err != nil {
		return err
	}
	return s.fresh(ctx, func(tx domain.Store, st *domain.ForgeCredentialState) error {
		if err := checkKey(ctx, tx, st, keys); err != nil {
			return err
		}
		// This process has the mark, so whatever ran before is over.
		return s.endOldWork(ctx, tx)
	})
}

// neverUsed reports whether the database never had a mark or a key.
func (s *Service) neverUsed(ctx context.Context) (bool, error) {
	var fresh bool
	err := s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
		st, err := tx.LockForgeCredentialState(ctx)
		if err != nil {
			return err
		}
		counts, err := tx.CountForgeCredentialKeys(ctx)
		fresh = st.Generation == 0 && st.ActiveKey == 0 && len(counts) == 0
		return err
	})
	return fresh, err
}

// checkKey decrypts the check value, or makes it if there is no key set yet.
func checkKey(ctx context.Context, tx domain.Store, st *domain.ForgeCredentialState, keys *Keyring) error {
	if st.ActiveKey == 0 {
		counts, err := tx.CountForgeCredentialKeys(ctx)
		if err != nil {
			return err
		}
		if len(counts) > 0 {
			return off("the database has credentials but no active key")
		}
		versions := keys.Versions()
		st.ActiveKey = versions[len(versions)-1]
	} else {
		plain, err := keys.open(st.KeyCheck, keyCheckAAD)
		if err != nil || string(plain) != keyCheckValue {
			return off("the key file doesn't have the right key version %d", st.KeyCheck.KeyVersion)
		}
		if !keys.has(st.ActiveKey) {
			return off("the key file lacks the active key version %d", st.ActiveKey)
		}
		if st.KeyCheck.KeyVersion == st.ActiveKey {
			return nil
		}
	}
	var err error
	if st.KeyCheck, err = keys.seal(st.ActiveKey, []byte(keyCheckValue), keyCheckAAD); err != nil {
		return err
	}
	return tx.SaveForgeCredentialState(ctx, st)
}

// report tells the other servers that this one runs, and which keys it has. It
// fails if there is another one: this version supports a single replica.
func (s *Service) report(ctx context.Context, id string, versions []int64) error {
	var others error
	err := s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
		if _, err := tx.LockForgeCredentialState(ctx); err != nil {
			return err
		}
		if others = s.alone(ctx, tx, id); errors.Is(others, errTakenOver) {
			return others
		}
		return tx.SaveCredentialReplica(ctx, &domain.CredentialReplica{ID: id, Session: s.session, KeyVersions: versions, Seen: s.opts.now()})
	})
	if err != nil {
		return err
	}
	s.replica = id
	return others
}

var errTakenOver = errors.New("another server uses a copy of this freshness mark")

// alone fails if another server runs, also one with a copy of the same mark.
func (s *Service) alone(ctx context.Context, tx domain.Store, id string) error {
	replicas, err := tx.ListCredentialReplicas(ctx)
	if err != nil {
		return err
	}
	seen := false
	for _, r := range replicas {
		if r.ID == id {
			seen = r.Session == s.session
			if s.replica == id && !seen {
				return off("%w", errTakenOver)
			}
			continue
		}
		if s.opts.now().Sub(r.Seen) < replicaTimeout {
			return off("more than one server uses this database, which isn't supported")
		}
	}
	if s.replica == id && !seen {
		return off("the database lost the record of this server")
	}
	return nil
}

// fresh runs fn in a transaction, but only if the mark and the database belong
// together. It first finishes a change that is pending in the mark, by making it
// again in the database. Callers hold mu.
func (s *Service) fresh(ctx context.Context, fn func(tx domain.Store, st *domain.ForgeCredentialState) error) error {
	return s.freshClaim(ctx, nil, nil, fn)
}

// freshClaim is fresh for a claim that may be pending already: only the same
// operation can make it again with within.
func (s *Service) freshClaim(ctx context.Context, claim *Change, within within, fn func(tx domain.Store, st *domain.ForgeCredentialState) error) error {
	for range 3 {
		if s.mark == nil {
			return off("the freshness mark isn't held")
		}
		m, err := s.mark.Read()
		if errors.Is(err, ErrNoMark) || errors.Is(err, errMarkDamaged) {
			return off("%w: %w", err, ErrRecoveryNeeded)
		}
		if err != nil {
			return off("the freshness mark can't be reached: %w", pathless(err))
		}
		p := m.Pending
		err = s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
			st, err := tx.LockForgeCredentialState(ctx)
			if err != nil {
				return err
			}
			switch {
			case m.Generation != st.Generation, p != nil && p.Kind == ChangeRecovery:
				return off("%w", ErrRecoveryNeeded)
			case p == nil && m.Current == st.ChangeID:
				return fn(tx, st)
			case p != nil && p.ID == st.ChangeID:
				return nil // only the mark is behind
			case p != nil && m.Current == st.ChangeID:
				var redo func(domain.Store, *domain.ForgeCredential) error
				if claim != nil && p.Kind == ChangeClaim && p.Credential == claim.Credential && p.Operation == claim.Operation {
					redo = within
				}
				return s.apply(ctx, tx, st, p, redo)
			default:
				return off("%w", ErrRecoveryNeeded)
			}
		})
		if err != nil || p == nil {
			return err
		}
		if err := s.mark.Write(MarkState{Generation: m.Generation, Current: p.ID}); err != nil {
			return off("the freshness mark can't be written: %w", pathless(err))
		}
	}
	return off("the freshness mark doesn't settle")
}

type within = func(tx domain.Store, c *domain.ForgeCredential) error

// track makes a tracked change: first pending in the mark, then in the
// database, then done in the mark. Callers hold mu.
func (s *Service) track(ctx context.Context, c *Change, do within) error {
	c.ID = uuid.NewString()
	var before MarkState
	if err := s.fresh(ctx, func(_ domain.Store, st *domain.ForgeCredentialState) error {
		before = MarkState{Generation: st.Generation, Current: st.ChangeID}
		return nil
	}); err != nil {
		return err
	}
	pending := before
	pending.Pending = c
	if err := s.mark.Write(pending); err != nil {
		return fmt.Errorf("write the pending change to the mark: %w", pathless(err))
	}
	if err := s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
		st, err := tx.LockForgeCredentialState(ctx)
		if err != nil {
			return err
		}
		if st.Generation != before.Generation || st.ChangeID != before.Current {
			return off("%w", ErrRecoveryNeeded)
		}
		return s.apply(ctx, tx, st, c, do)
	}); err != nil {
		return err
	}
	if err := s.mark.Write(MarkState{Generation: before.Generation, Current: c.ID}); err != nil {
		return fmt.Errorf("complete the change in the mark: %w", pathless(err))
	}
	return nil
}

// apply makes a tracked change in the database and takes its ID. It can run
// again for the same change.
func (s *Service) apply(ctx context.Context, tx domain.Store, st *domain.ForgeCredentialState, ch *Change, do within) error {
	c, err := tx.LockForgeCredential(ctx, ch.Credential)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	// A credential that a restored database doesn't know has nothing to lose.
	if c != nil && c.State != domain.CredentialEnded {
		lost := func(*domain.CredentialWork) bool { return true }
		switch ch.Kind {
		case ChangeNarrow:
			c.Actions = without(c.Actions, ch.Actions)
			c.Repositories = without(c.Repositories, ch.Repositories)
			lost = ch.hits
			if len(c.Actions) == 0 || len(c.Repositories) == 0 {
				s.end(c, ch.Reason)
				lost = func(*domain.CredentialWork) bool { return true }
			}
		case ChangeClaim:
			lost = func(*domain.CredentialWork) bool { return false }
			switch {
			case c.State == domain.CredentialActive && c.Operation == ch.Operation:
			case do != nil && s.claimable(c):
				c.State, c.Operation, c.ExpiresAt = domain.CredentialActive, ch.Operation, time.Time{}
				if c.Purpose == domain.CredentialImport {
					c.ExpiresAt = s.opts.now().Add(importLifetime)
				}
			default:
				// What the operation made with it can't be rebuilt here.
				s.end(c, "its start was interrupted")
				lost = func(*domain.CredentialWork) bool { return true }
			}
		default:
			s.end(c, ch.Reason)
		}
		c.Revision++
		if c.Blocked != "" && ch.covers(c.Blocked) {
			c.Blocked = ""
		}
		if err := tx.UpdateForgeCredential(ctx, c); err != nil {
			return err
		}
		if ch.Kind == ChangeClaim && do != nil && c.State == domain.CredentialActive {
			if err := do(tx, c); err != nil {
				return err
			}
		}
		if err := s.cancelQueued(ctx, tx, c.ID, lost, ch.Reason); err != nil {
			return err
		}
	}
	st.ChangeID = ch.ID
	return tx.SaveForgeCredentialState(ctx, st)
}

func (s *Service) end(c *domain.ForgeCredential, reason string) {
	c.State, c.Secret, c.Blocked = domain.CredentialEnded, domain.SealedSecret{}, ""
	c.EndedAt, c.EndedReason = s.opts.now(), reason
}

func (s *Service) claimable(c *domain.ForgeCredential) bool {
	return c.State == domain.CredentialReserved && c.Blocked == "" && s.opts.now().Before(c.ExpiresAt)
}

func (s *Service) cancelQueued(ctx context.Context, tx domain.Store, id string, lost func(*domain.CredentialWork) bool, reason string) error {
	work, err := tx.ListOpenCredentialWork(ctx, id)
	if err != nil {
		return err
	}
	for _, w := range work {
		if w.State == domain.CredentialWorkQueued && lost(w) {
			if err := s.finish(ctx, tx, w, domain.CredentialWorkCancelled, reason); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) finish(ctx context.Context, tx domain.Store, w *domain.CredentialWork, state domain.CredentialWorkState, reason string) error {
	w.State, w.Reason, w.Updated = state, reason, s.opts.now()
	return tx.UpdateCredentialWork(ctx, w)
}

// hits reports whether a narrowing takes away what w needs.
func (ch *Change) hits(w *domain.CredentialWork) bool {
	return ch.Kind != ChangeNarrow || slices.Contains(ch.Actions, w.Action) || slices.Contains(ch.Repositories, w.Repository)
}

// covers reports whether ch does everything that blocked asks for.
func (ch *Change) covers(blocked string) bool {
	var b Change
	if ch.Kind == ChangeEnd {
		return true
	}
	return json.Unmarshal([]byte(blocked), &b) == nil && ch.Kind == ChangeNarrow && b.Kind == ChangeNarrow &&
		len(without(b.Actions, ch.Actions)) == 0 && len(without(b.Repositories, ch.Repositories)) == 0
}

func without(list, remove []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return slices.Contains(remove, v) })
}

// pathless drops file names from an error, because the health report is public.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// inside reports whether path is in dir, with links resolved as far as they exist.
func inside(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(resolve(dir), resolve(path))
	return err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func resolve(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	if parent := filepath.Dir(path); parent != path {
		return filepath.Join(resolve(parent), filepath.Base(path))
	}
	return path
}
