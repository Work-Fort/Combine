package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// redactErr takes the token out of an error.
func redactErr(token domain.ForgeToken, err error) error {
	if err == nil {
		return nil
	}
	if text := err.Error(); token.Redact(text) != text {
		return errors.New(token.Redact(text)) // without the original, which has the token
	}
	return err
}

// New is a credential to store.
type New struct {
	Owner    domain.CredentialOwner
	Provider string
	Purpose  domain.CredentialPurpose
	Token    string
	Actions  []string
	// Repositories are the exact OWNER/REPO names.
	Repositories []string
	// Until ends the credential if nothing claimed it. An import has at most
	// MaxImportReservation.
	Until time.Time
	// Operation claims the credential at once. Then Until isn't used.
	Operation string
}

// Create stores a credential. within runs in the same transaction, for the
// caller's own records; it may be nil and must use only tx.
func (s *Service) Create(ctx context.Context, n New, within within) (*domain.ForgeCredential, error) {
	now := s.opts.now()
	c := &domain.ForgeCredential{
		ID: uuid.NewString(), Owner: n.Owner, Provider: n.Provider, Purpose: n.Purpose,
		State: domain.CredentialReserved, Actions: slices.Clone(n.Actions), Repositories: slices.Clone(n.Repositories),
		Revision: 1, CreatedAt: now, ExpiresAt: n.Until,
	}
	switch {
	case n.Owner.Issuer == "" || n.Owner.Subject == "":
		return nil, errors.New("a credential needs an owner")
	case n.Token == "" || strings.ContainsAny(n.Token, "\r\n\x00"):
		return nil, errors.New("the token is empty or not valid")
	case n.Purpose != domain.CredentialImport && n.Purpose != domain.CredentialGrant:
		return nil, errors.New("unknown purpose of a credential")
	case s.opts.Providers[n.Provider].Origin == "":
		return nil, errors.New("no origin is configured for this forge")
	case len(n.Actions) == 0 || slices.Contains(n.Actions, ""):
		return nil, errors.New("a credential needs actions")
	case len(n.Repositories) == 0 || slices.ContainsFunc(n.Repositories, func(r string) bool { return !domain.ValidForgeRepository(r) }):
		return nil, errors.New("a credential needs repositories as OWNER/REPO")
	}
	if n.Operation != "" {
		c.State, c.Operation, c.ExpiresAt = domain.CredentialActive, n.Operation, time.Time{}
		if n.Purpose == domain.CredentialImport {
			c.ExpiresAt = now.Add(importLifetime)
		}
	} else if !n.Until.After(now) || (n.Purpose == domain.CredentialImport && n.Until.After(now.Add(MaxImportReservation))) {
		return nil, errors.New("a reserved credential needs an end time, for an import within an hour")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.checked(ctx, func(tx domain.Store, st *domain.ForgeCredentialState) (err error) {
		if c.Secret, err = s.keys.seal(st.ActiveKey, []byte(n.Token), credentialAAD(c)); err != nil {
			return off("%w", err)
		}
		if err := tx.CreateForgeCredential(ctx, c); err != nil {
			return err
		}
		if within != nil {
			return within(tx, c)
		}
		return nil
	})
	if err != nil {
		return nil, redactErr(domain.NewForgeToken(s.opts.Providers[n.Provider].User, n.Token), err)
	}
	return c, nil
}

// checked is fresh, and also makes sure that the service is ready and that no
// other server runs. Callers hold mu.
func (s *Service) checked(ctx context.Context, fn func(tx domain.Store, st *domain.ForgeCredentialState) error) error {
	return s.checkedClaim(ctx, nil, nil, fn)
}

func (s *Service) checkedClaim(ctx context.Context, claim *domain.CredentialChange, do within, fn func(tx domain.Store, st *domain.ForgeCredentialState) error) error {
	if !s.ready {
		s.problemMu.Lock()
		defer s.problemMu.Unlock()
		if s.offErr != nil {
			return s.offErr
		}
		return ErrOff
	}
	err := s.freshClaim(ctx, claim, do, func(tx domain.Store, st *domain.ForgeCredentialState) error {
		if err := s.alone(ctx, tx, s.replica); err != nil {
			return err
		}
		return fn(tx, st)
	})
	if errors.Is(err, ErrOff) {
		s.note(err)
	}
	return err
}

// Claim is the single use of a reserved credential: operation gets it. within
// runs in the same transaction, to record the operation or bind the grant.
//
// The same operation may claim again and gets the same answer, without within if
// it was done. If a claim fails after it was written to the mark, only the same
// operation can still finish it. Anything else that happens first ends the
// credential, because it could have been used.
func (s *Service) Claim(ctx context.Context, id string, owner domain.CredentialOwner, operation string, do within) (*domain.ForgeCredential, error) {
	if operation == "" {
		return nil, errors.New("a claim needs an operation")
	}
	if do == nil {
		do = func(domain.Store, *domain.ForgeCredential) error { return nil }
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := &domain.CredentialChange{Kind: domain.CredentialChangeClaim, Credential: id, Operation: operation}
	var c *domain.ForgeCredential
	look := func(tx domain.Store, _ *domain.ForgeCredentialState) (err error) {
		c, err = tx.LockForgeCredential(ctx, id)
		if errors.Is(err, domain.ErrNotFound) {
			return ErrUnusable
		}
		if err != nil {
			return err
		}
		if c.Owner != owner || !(s.claimable(c) || (c.State == domain.CredentialActive && c.Blocked == "" && c.Operation == operation)) {
			return ErrUnusable
		}
		return nil
	}
	if err := s.checkedClaim(ctx, ch, do, look); err != nil {
		return nil, err
	}
	if c.State == domain.CredentialActive {
		return c, nil
	}
	if err := s.track(ctx, ch, do); err != nil {
		return nil, err
	}
	if err := s.checked(ctx, look); err != nil {
		return nil, err
	}
	return c, nil
}

// Claimable returns nil if owner could claim the credential now.
func (s *Service) Claimable(ctx context.Context, id string, owner domain.CredentialOwner) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checked(ctx, func(tx domain.Store, _ *domain.ForgeCredentialState) error {
		c, err := tx.LockForgeCredential(ctx, id)
		if errors.Is(err, domain.ErrNotFound) || (err == nil && (c.Owner != owner || !s.claimable(c))) {
			return ErrUnusable
		}
		return err
	})
}

// End takes all access away and deletes the token. When it returns nil, no use
// runs any more and a restore can't bring it back. ErrUnconfirmed means that use
// has stopped but the call must be repeated. It must not be called from inside a
// use of the same credential.
func (s *Service) End(ctx context.Context, id, reason string) error {
	return s.take(ctx, &domain.CredentialChange{Kind: domain.CredentialChangeEnd, Credential: id, Reason: reason})
}

// Narrow takes actions and repositories away, like End. Without any left, the
// credential ends.
func (s *Service) Narrow(ctx context.Context, id string, actions, repositories []string, reason string) error {
	if len(actions) == 0 && len(repositories) == 0 {
		return errors.New("nothing to take away")
	}
	return s.take(ctx, &domain.CredentialChange{Kind: domain.CredentialChangeNarrow, Credential: id, Actions: actions, Repositories: repositories, Reason: reason})
}

func (s *Service) take(ctx context.Context, ch *domain.CredentialChange) error {
	s.mu.Lock()
	err := s.takeLocked(ctx, ch)
	s.mu.Unlock()
	// Also after a failure: whatever runs must stop.
	werr := s.waitUses(ctx, func(w *domain.CredentialWork) bool { return w.Credential == ch.Credential && hits(ch, w) })
	if err == nil {
		err = werr
	}
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if !errors.Is(err, ErrUnconfirmed) {
		err = fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	return err
}

func (s *Service) takeLocked(ctx context.Context, ch *domain.CredentialChange) error {
	needed := false
	err := s.fresh(ctx, func(tx domain.Store, _ *domain.ForgeCredentialState) error {
		c, err := tx.LockForgeCredential(ctx, ch.Credential)
		if err != nil {
			return err
		}
		if c.State == domain.CredentialEnded {
			return nil
		}
		include(ch, c.Blocked)
		needed = ch.Kind == domain.CredentialChangeEnd || c.Blocked != "" ||
			len(without(c.Actions, ch.Actions)) < len(c.Actions) || len(without(c.Repositories, ch.Repositories)) < len(c.Repositories)
		return nil
	})
	if err == nil && needed {
		err = s.track(ctx, ch, nil)
	}
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		return err
	}
	return errors.Join(err, s.block(ctx, ch))
}

// include adds a change that was blocked before.
func include(ch *domain.CredentialChange, blocked string) {
	var b domain.CredentialChange
	if blocked == "" || ch.Kind == domain.CredentialChangeEnd {
		return
	}
	if json.Unmarshal([]byte(blocked), &b) != nil || b.Kind != domain.CredentialChangeNarrow {
		ch.Kind, ch.Actions, ch.Repositories = domain.CredentialChangeEnd, nil, nil
		return
	}
	ch.Actions = append(slices.Clone(ch.Actions), b.Actions...)
	ch.Repositories = append(slices.Clone(ch.Repositories), b.Repositories...)
}

// block stops use of a credential in the database when the mark can't be
// written. It isn't a confirmed change.
func (s *Service) block(ctx context.Context, ch *domain.CredentialChange) error {
	return s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
		if _, err := tx.LockForgeCredentialState(ctx); err != nil {
			return err
		}
		c, err := tx.LockForgeCredential(ctx, ch.Credential)
		if errors.Is(err, domain.ErrNotFound) || (err == nil && c.State == domain.CredentialEnded) {
			return nil
		}
		if err != nil {
			return err
		}
		b := *ch
		include(&b, c.Blocked)
		data, err := json.Marshal(b)
		if err != nil {
			return err
		}
		c.Blocked = string(data)
		return tx.UpdateForgeCredential(ctx, c)
	})
}

// Request is one use of a credential.
type Request struct {
	Credential string
	Action     string
	// Repository is the exact OWNER/REPO.
	Repository string
	// Revision is the one the caller decided with.
	Revision int64
	// Operation must be the one that claimed an import. It is empty before.
	Operation string
	// Work is the ID that Enqueue gave, for work that waited.
	Work string
	// More keeps the token of an import after this use, because the same fetch
	// needs another one. The caller then ends the credential on every way out.
	More bool
	// Check runs in the transaction that allows the use, for the caller's own
	// records. An error refuses it. It may be nil and must use only tx.
	Check func(tx domain.Store, c *domain.ForgeCredential) error
	// Look lets a reserved credential be used to look at its target.
	Look bool
}

// allowed checks a request against the credential as it is now.
func (s *Service) allowed(c *domain.ForgeCredential, r Request) bool {
	if c.Blocked != "" || (!c.ExpiresAt.IsZero() && !s.opts.now().Before(c.ExpiresAt)) {
		return false
	}
	switch c.Purpose {
	case domain.CredentialImport:
		if c.State == domain.CredentialEnded || c.Operation != r.Operation {
			return false
		}
	default:
		if c.State != domain.CredentialActive && !(r.Look && c.State == domain.CredentialReserved) {
			return false
		}
	}
	return c.Revision == r.Revision && slices.Contains(c.Actions, r.Action) && slices.Contains(c.Repositories, r.Repository)
}

// Enqueue records work that will use the credential later. within runs in the
// same transaction. The use is checked again when it runs.
func (s *Service) Enqueue(ctx context.Context, r Request, within within) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.newWork(r, domain.CredentialWorkQueued)
	return w.ID, s.checked(ctx, func(tx domain.Store, _ *domain.ForgeCredentialState) error {
		c, err := s.usable(ctx, tx, r)
		if err != nil {
			return err
		}
		if err := tx.CreateCredentialWork(ctx, w); err != nil || within == nil {
			return err
		}
		return within(tx, c)
	})
}

func (s *Service) newWork(r Request, state domain.CredentialWorkState) *domain.CredentialWork {
	now := s.opts.now()
	return &domain.CredentialWork{
		ID: uuid.NewString(), Credential: r.Credential, Action: r.Action, Repository: r.Repository,
		Revision: r.Revision, State: state, Session: s.session, Created: now, Updated: now,
	}
}

func (s *Service) usable(ctx context.Context, tx domain.Store, r Request) (*domain.ForgeCredential, error) {
	c, err := tx.LockForgeCredential(ctx, r.Credential)
	if errors.Is(err, domain.ErrNotFound) || (err == nil && !s.allowed(c, r)) {
		return nil, ErrUnusable
	}
	if err == nil && r.Check != nil {
		err = r.Check(tx, c)
	}
	return c, err
}

// Use gives the token to fn for one attempt. Every attempt, retry and queued
// write needs its own call. fn must stop when its context ends, must send the
// token only to origin, and must not keep it. Errors come back without the
// token. The token of an import is deleted once fn succeeded for the operation
// that claimed it, unless r.More is set.
func (s *Service) Use(ctx context.Context, r Request, fn func(ctx context.Context, origin string, token domain.ForgeToken) error) error {
	uctx, u, c, token, err := s.dispatch(ctx, r)
	if err != nil {
		return err
	}
	err = func() error {
		defer s.finishUse(ctx, u)
		return redactErr(token, fn(uctx, s.opts.Providers[c.Provider].Origin, token))
	}()
	if err == nil && c.Purpose == domain.CredentialImport && c.Operation != "" && !r.More {
		// If it can't be confirmed the token is blocked, and Maintain goes on.
		if eerr := s.End(context.WithoutCancel(ctx), c.ID, "the fetch ended"); eerr != nil {
			s.opts.Logger.Warn("deleting the token of an import is not confirmed yet", "credential", c.ID, "err", eerr)
		}
	}
	return err
}

// Git runs one git command with the token, as domain.ForgeGit does.
func (s *Service) Git(ctx context.Context, r Request, call domain.ForgeGitCall) (string, error) {
	var out string
	err := s.Use(ctx, r, func(ctx context.Context, origin string, token domain.ForgeToken) error {
		var err error
		out, err = s.opts.Git.RunWithToken(ctx, origin, r.Repository, token, call)
		return err
	})
	return out, err
}

// dispatch makes every check and records the use, all in one transaction that
// writes to the primary database.
func (s *Service) dispatch(ctx context.Context, r Request) (context.Context, *use, *domain.ForgeCredential, domain.ForgeToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var c *domain.ForgeCredential
	var token domain.ForgeToken
	w := s.newWork(r, domain.CredentialWorkRunning)
	err := s.checked(ctx, func(tx domain.Store, _ *domain.ForgeCredentialState) (err error) {
		if c, err = s.usable(ctx, tx, r); err != nil {
			return err
		}
		if s.opts.Providers[c.Provider].Origin == "" {
			return ErrUnusable
		}
		plain, err := s.keys.open(c.Secret, credentialAAD(c))
		if err != nil {
			return fmt.Errorf("%w: %w", ErrUnusable, err)
		}
		token = domain.NewForgeToken(s.opts.Providers[c.Provider].User, string(plain))
		if r.Work == "" {
			return tx.CreateCredentialWork(ctx, w)
		}
		q, err := tx.GetCredentialWork(ctx, r.Work)
		if errors.Is(err, domain.ErrNotFound) || (err == nil && (q.State != domain.CredentialWorkQueued || q.Credential != r.Credential ||
			q.Action != r.Action || q.Repository != r.Repository || q.Revision != r.Revision)) {
			return ErrUnusable
		}
		if err != nil {
			return err
		}
		q.Session = s.session
		w = q
		return s.finish(ctx, tx, q, domain.CredentialWorkRunning, "")
	})
	if err != nil {
		return nil, nil, nil, domain.ForgeToken{}, err
	}
	uctx, cancel := context.WithCancel(ctx)
	u := &use{work: w, cancel: cancel, done: make(chan struct{})}
	s.uses[w.ID] = u
	return uctx, u, c, token, nil
}

func (s *Service) finishUse(ctx context.Context, u *use) {
	u.cancel()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.opts.wait)
	defer cancel()
	done := *u.work
	if err := s.opts.Store.Transaction(ctx, func(tx domain.Store) error {
		return s.finish(ctx, tx, &done, domain.CredentialWorkDone, "")
	}); err != nil {
		s.opts.Logger.Warn("recording the end of a use failed, it is done later", "err", err)
	}
	s.mu.Lock()
	delete(s.uses, u.work.ID)
	s.mu.Unlock()
	close(u.done)
}

// waitUses stops the matching uses and waits until they ended.
func (s *Service) waitUses(ctx context.Context, match func(*domain.CredentialWork) bool) error {
	ctx, cancel := context.WithTimeout(ctx, s.opts.wait)
	defer cancel()
	s.mu.Lock()
	var running []*use
	for _, u := range s.uses {
		if match(u.work) {
			u.cancel()
			running = append(running, u)
		}
	}
	s.mu.Unlock()
	for _, u := range running {
		select {
		case <-u.done:
		case <-ctx.Done():
			return fmt.Errorf("%w: a use still runs", ErrUnconfirmed)
		}
	}
	return nil
}
