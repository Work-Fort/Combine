package provisioning

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

// importWork is what this server is doing about imports.
type importWork struct {
	// starting is held while an import is stored, so that the limit holds.
	starting *sync.Mutex
	wake     chan struct{}

	mu   *sync.Mutex
	runs map[string]*importRun
}

type importRun struct {
	stop context.CancelCauseFunc
	done chan struct{}
}

func newImportWork() importWork {
	return importWork{starting: &sync.Mutex{}, wake: make(chan struct{}, 1), mu: &sync.Mutex{}, runs: map[string]*importRun{}}
}

var (
	// errLost means that the import has ended, or that another worker has it.
	errLost = errors.New("this worker no longer has the import")
	errTime = errors.New("the import took too long")
	// errNoContent means that staged content is gone, though it should be there.
	errNoContent = errors.New("the staged content is missing")
)

func (s *Service) wakeImports() {
	select {
	case s.work.wake <- struct{}{}:
	default:
	}
}

// RunImports does the work of all imports until ctx is done: it goes on with those
// that a restart cut off, ends those that nobody confirmed, and removes staged
// content that is no longer needed. It returns when all of it has stopped.
func (s *Service) RunImports(ctx context.Context) {
	if !s.canImport() {
		return
	}
	var workers sync.WaitGroup
	defer workers.Wait()
	tick := time.NewTicker(s.cfg.Imports.Every)
	defer tick.Stop()
	for {
		s.sweepImports(ctx, &workers)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.work.wake:
		}
	}
}

func (s *Service) sweepImports(ctx context.Context, workers *sync.WaitGroup) {
	ids, err := s.cfg.Store.ListOpenImports(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.FromContext(ctx).Error("cannot list imports", "err", err)
		}
		return
	}
	for _, id := range ids {
		i, err := s.cfg.Store.LockImport(ctx, id)
		switch {
		case err != nil:
			if ctx.Err() == nil {
				log.FromContext(ctx).Error("cannot read an import", "operation", id, "err", err)
			}
		case s.overdue(i):
			s.expire(ctx, i) // logs its error; the next round tries again
		case i.Final():
			s.dispose(ctx, id)
		case i.State == domain.ImportRunning && !i.Leased(s.cfg.Imports.Now()):
			s.startWorker(ctx, id, workers)
		}
	}
}

// startWorker works on an import in the background, unless this server does already.
func (s *Service) startWorker(ctx context.Context, id string, workers *sync.WaitGroup) {
	s.work.mu.Lock()
	defer s.work.mu.Unlock()
	if s.work.runs[id] != nil {
		return
	}
	ctx, stop := context.WithCancelCause(ctx)
	run := &importRun{stop: stop, done: make(chan struct{})}
	s.work.runs[id] = run
	workers.Go(func() {
		defer func() {
			stop(nil)
			s.work.mu.Lock()
			delete(s.work.runs, id)
			s.work.mu.Unlock()
			close(run.done)
		}()
		s.runImport(ctx, stop, id)
	})
}

// stopImport stops the worker of this server, if it has the import, and waits for it.
// A worker of another server notices the end when it next reports.
func (s *Service) stopImport(ctx context.Context, id string) {
	s.work.mu.Lock()
	run := s.work.runs[id]
	s.work.mu.Unlock()
	if run == nil {
		return
	}
	run.stop(errLost)
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	select {
	case <-run.done:
	case <-ctx.Done():
	}
}

// update changes a running import that worker has, and renews its lease.
func (s *Service) update(ctx context.Context, id, worker string, change func(*domain.RepoImport)) error {
	return s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		if i.State != domain.ImportRunning || i.Worker != worker {
			return errLost
		}
		now := s.cfg.Imports.Now()
		i.UpdatedAt, i.LeaseUntil = now, now.Add(s.cfg.Imports.Lease)
		change(i)
		return tx.SaveImport(ctx, i)
	})
}

// claim gives a running import to worker, unless another one has it.
func (s *Service) claim(ctx context.Context, id, worker string) error {
	return s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		now := s.cfg.Imports.Now()
		if i.State != domain.ImportRunning || i.Leased(now) {
			return errLost
		}
		i.Worker, i.LeaseUntil = worker, now.Add(s.cfg.Imports.Lease)
		return tx.SaveImport(ctx, i)
	})
}

// release gives the import back, whatever its state is.
func (s *Service) release(ctx context.Context, id, worker string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	if err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil || i.Worker != worker {
			return err
		}
		i.Worker, i.LeaseUntil = "", time.Time{}
		return tx.SaveImport(ctx, i)
	}); err != nil {
		log.FromContext(ctx).Warn("cannot give an import back; it goes on when the lease ends", "operation", id, "err", err)
	}
	s.dispose(ctx, id)
}

func (s *Service) runImport(ctx context.Context, stop context.CancelCauseFunc, id string) {
	logger := log.FromContext(ctx).With("operation", id)
	worker := uuid.NewString()
	if err := s.claim(ctx, id, worker); err != nil {
		if !errors.Is(err, errLost) && ctx.Err() == nil {
			logger.Error("cannot take an import", "err", err)
		}
		return
	}
	defer s.release(ctx, id, worker)

	var received atomic.Int64
	beating := make(chan struct{})
	beat, endBeat := context.WithCancel(ctx)
	go func() {
		defer close(beating)
		s.keepLease(beat, stop, id, worker, &received)
	}()
	err := s.runPhases(ctx, id, worker, &received)
	endBeat()
	<-beating

	var refused *delegation.Error
	switch {
	case err == nil:
	case errors.Is(err, errLost) || errors.Is(context.Cause(ctx), errLost):
		logger.Info("import stopped: it was ended or taken over")
	case ctx.Err() != nil:
		logger.Info("import interrupted; it goes on after the restart")
	case errors.As(err, &refused) && refused.Code != codeUnavailable:
		logger.Warn("import failed", "code", refused.Code, "err", refused)
		if _, err := s.end(ctx, id, domain.ImportFailed, refused, nil); err != nil {
			logger.Error("cannot save that an import failed; it is tried again", "err", err)
		}
	default:
		logger.Warn("import interrupted; it is tried again", "err", err)
	}
}

// keepLease renews the lease and reports the progress. It stops the worker once it
// lost the import, or can't tell any more.
func (s *Service) keepLease(ctx context.Context, stop context.CancelCauseFunc, id, worker string, received *atomic.Int64) {
	every := max(s.cfg.Imports.Lease/6, 50*time.Millisecond)
	tick := time.NewTicker(every)
	defer tick.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		err := s.update(ctx, id, worker, func(i *domain.RepoImport) { i.ReceivedBytes = max(i.ReceivedBytes, received.Load()) })
		switch {
		case err == nil:
			last = time.Now()
		case ctx.Err() != nil:
			return
		case errors.Is(err, errLost) || time.Since(last) > s.cfg.Imports.Lease/2:
			stop(errLost)
			return
		}
	}
}

// runPhases goes on with an import from wherever it is. A refusal ends the import,
// unless its code is UNAVAILABLE; any other error means to try again later.
func (s *Service) runPhases(ctx context.Context, id, worker string, received *atomic.Int64) error {
	// An earlier publication may have been cut off before it was saved.
	if err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		return s.restage(ctx, tx, i)
	}); err != nil {
		return err
	}
	i, err := s.cfg.Store.LockImport(ctx, id)
	if err != nil {
		return err
	}
	_, sealed, err := s.cfg.Imports.Files.Sealed(id)
	if err != nil {
		return err
	}
	if !sealed {
		if !i.FetchedAt.IsZero() {
			// Never a second fetch.
			return s.lostContent(ctx, id, errNoContent)
		}
		if err := s.fetch(ctx, i, received); err != nil {
			return err
		}
	}
	if err := s.update(ctx, id, worker, func(i *domain.RepoImport) {
		if i.FetchedAt.IsZero() {
			i.FetchedAt = s.cfg.Imports.Now()
		}
		i.Phase, i.ReceivedBytes = domain.ImportChecking, max(i.ReceivedBytes, received.Load())
	}); err != nil {
		return err
	}
	if i, err = s.cfg.Store.LockImport(ctx, id); err != nil {
		return err
	}

	pub := publication{
		caller: domain.Caller{
			Subject: i.CallerID, Username: i.Caller.Username, Scopes: i.Caller.Scopes, AuthMethod: i.Caller.AuthMethod,
			Type: i.Caller.Type, Principal: i.Caller.Principal,
		},
		ask: delegation.Request{Operation: delegation.StartImport, ProjectID: i.ProjectID, Target: i.Name},
		// What the person confirmed at the start.
		scope: commonv1.AudienceScope(i.Audience), digest: i.AudienceDigest,
		ready: func(i *domain.RepoImport) bool { return i.State == domain.ImportRunning && i.Worker == worker },
	}
	var refused *delegation.Error
	if pub.ask.Claim, refused = delegation.Execution(&commonv1.DelegatedExecutionContext{
		ActorIssuer: i.ActorIssuer, ActorSubject: i.ActorSubject, TeamId: i.TeamID, PlanId: i.PlanID, RunId: i.RunID, StepId: i.StepID,
	}); refused != nil {
		return refused
	}
	_, refused = s.cfg.Gate.ConfirmAudience(ctx, pub.caller, pub.ask, pub.scope, pub.digest)
	if refused == nil {
		if err := s.update(ctx, id, worker, func(i *domain.RepoImport) { i.Phase = domain.ImportPublishing }); err != nil {
			return err
		}
		if refused = s.publishOrEnd(ctx, id, pub); refused != nil && refused.Code == codeDenied {
			// It was allowed a moment ago. The next try finds out, and records it.
			return unavailable("The rights changed. Combine checks them again.")
		}
	}
	switch {
	case refused == nil:
		return nil
	case refused.Code == codeConfirmation || refused.Code == codeAudience:
		return s.wait(ctx, id, worker)
	case refused.Code == codeUnavailable && s.cfg.Imports.Now().After(i.FetchedAt.Add(domain.ImportWait)):
		// Staged content is never kept for longer.
		_, err := s.end(ctx, id, domain.ImportFailed, refused, nil)
		return err
	}
	return refused
}

// fetch stages the content of the source.
func (s *Service) fetch(ctx context.Context, i *domain.RepoImport, received *atomic.Int64) error {
	im := s.cfg.Imports
	limits, err := im.Limits(ctx)
	if err != nil {
		return err
	}
	tooLong := refuse(codeLimit, "The import took longer than this server allows.")
	left := i.CreatedAt.Add(limits.Duration).Sub(im.Now())
	if left <= 0 {
		return tooLong
	}
	// What an interrupted fetch left.
	if err := im.Files.Clean(i.ID); err != nil {
		return err
	}
	format, err := s.cfg.RefFormat(ctx)
	if err != nil {
		return err
	}
	staged, err := im.Files.Stage(ctx, i.ID, i.Description, format)
	if err != nil {
		return err
	}
	fetching, cancel := context.WithTimeoutCause(ctx, left, errTime)
	defer cancel()
	if i.ImportRef != "" {
		err = s.fetchPrivate(fetching, i, staged, limits.Bytes, received.Store)
	} else {
		err = im.Source.Fetch(fetching, im.Access, i.SourceURL, staged, limits.Bytes, received.Store)
	}
	if err == nil {
		err = im.Files.SetStagedBranch(ctx, staged, i.DefaultBranch)
	}
	if err == nil {
		// Whoever reads it as sealed never fetches again.
		return im.Files.Seal(i.ID, staged)
	}
	s.clean(ctx, im.Files.Discard(staged))
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(context.Cause(fetching), errTime):
		return tooLong
	case errors.Is(err, domain.ErrSourceTooLarge):
		return refuse(codeLimit, "The source is larger than this server allows.")
	case i.ImportRef != "" && asRefusal(err) != nil, errors.Is(err, credentials.ErrOff):
		return unavailable("This server can't use the access of the person now.") // tried again
	case i.ImportRef != "" && (errors.Is(err, credentials.ErrUnusable) || errors.Is(err, errSourceChanged) || errors.Is(err, domain.ErrSourceNotPublic) || forgeDenied(err)):
		log.FromContext(ctx).Info("a private source can't be read any more", "operation", i.ID, "err", err)
		return s.endUnavailable(ctx, i.ID, "The source can't be read with this access any more. A new import needs a new reference.")
	case errors.Is(err, domain.ErrSourceNotPublic):
		log.FromContext(ctx).Info("a source can't be imported", "operation", i.ID, "err", err)
		return refuse(codeNotPublic, msgNotPublic)
	}
	log.FromContext(ctx).Warn("cannot fetch a source", "operation", i.ID, "err", err)
	return s.endUnavailable(ctx, i.ID, "The source could not be read to the end.")
}

// endUnavailable ends an import with the code UNAVAILABLE, which otherwise means to
// try again.
func (s *Service) endUnavailable(ctx context.Context, id, message string) error {
	if _, err := s.end(ctx, id, domain.ImportFailed, unavailable(message), nil); err != nil {
		return err
	}
	return errLost
}

func (s *Service) lostContent(ctx context.Context, id string, err error) error {
	log.FromContext(ctx).Error("import failed", "operation", id, "err", err)
	return s.endUnavailable(ctx, id, "The fetched content is no longer there.")
}

// wait keeps the content private until somebody confirms the audience, or the time
// is up.
func (s *Service) wait(ctx context.Context, id, worker string) error {
	return s.update(ctx, id, worker, func(i *domain.RepoImport) {
		i.State, i.Phase = domain.ImportWaiting, domain.ImportChecking
		i.StagedUntil = i.FetchedAt.Add(domain.ImportWait)
		i.ErrorCode, i.ErrorMessage = int32(codeConfirmation), "Who would see the repository is no longer what was confirmed. Confirm it again."
		i.Worker, i.LeaseUntil = "", time.Time{}
	})
}

// end ends an import that isn't published, in one transaction with keep. Whichever
// ending comes first wins: it returns false if there was one, or if the import can't
// expire yet. Call dispose after it.
func (s *Service) end(ctx context.Context, id string, to domain.ImportState, why *delegation.Error, keep func(context.Context, domain.Store) error) (bool, error) {
	ended := false
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		if !i.Final() && (to != domain.ImportExpired || s.overdue(i)) {
			ended = true
			i.State, i.Phase, i.UpdatedAt = to, "", s.cfg.Imports.Now()
			i.ErrorCode, i.ErrorMessage = 0, ""
			if why != nil {
				i.ErrorCode, i.ErrorMessage = int32(why.Code), why.Message
			}
			if err := tx.SaveImport(ctx, i); err != nil {
				return err
			}
			if err := s.cfg.Grants.Release(ctx, tx, i.GrantID, i.ID); err != nil {
				return err
			}
		}
		if keep != nil {
			return keep(ctx, tx)
		}
		return nil
	})
	return ended && err == nil, err
}

// dispose removes the staged content of an import that ended without a repository,
// and saves that once it is certain. It leaves it to RunImports if a worker still
// has the import or if anything fails.
func (s *Service) dispose(ctx context.Context, id string) {
	ctx = context.WithoutCancel(ctx)
	if i, err := s.cfg.Store.LockImport(ctx, id); err == nil && i.Final() && i.DisposedAt.IsZero() {
		// Also while a worker has it.
		if err := s.dropToken(ctx, i); err != nil {
			log.FromContext(ctx).Warn("deleting the token of an import is not confirmed yet", "operation", id, "err", err)
		}
	}
	disposable := func(tx domain.Store) (*domain.RepoImport, error) {
		i, err := tx.LockImport(ctx, id)
		if err != nil || !i.Final() || i.State == domain.ImportPublished || !i.DisposedAt.IsZero() || i.Leased(s.cfg.Imports.Now()) {
			return nil, err
		}
		return i, nil
	}
	found := false
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := disposable(tx)
		if err != nil || i == nil {
			return err
		}
		found = true
		return s.restage(ctx, tx, i)
	})
	if err == nil && found {
		// Not in a transaction, because it can take long. Nothing uses it any more.
		if err = s.cfg.Imports.Files.Clean(id); err == nil {
			err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
				i, err := disposable(tx)
				if err != nil || i == nil {
					return err
				}
				i.DisposedAt = s.cfg.Imports.Now()
				i.UpdatedAt, i.Worker, i.LeaseUntil = i.DisposedAt, "", time.Time{}
				return tx.SaveImport(ctx, i)
			})
		}
	}
	if err != nil {
		log.FromContext(ctx).Error("cannot remove the staged content of an import; it is tried again", "operation", id, "err", err)
	}
}

// restage takes the name from a directory that this import published without saving
// it. The caller has the import locked.
func (s *Service) restage(ctx context.Context, tx domain.Store, i *domain.RepoImport) error {
	if i.State == domain.ImportPublished {
		return nil
	}
	if _, err := tx.GetRepoByName(ctx, i.Name); !errors.Is(err, domain.ErrRepoNotFound) {
		return err // it belongs to that repository
	}
	maker, _, err := s.cfg.Imports.Files.MadeBy(i.Name)
	if err != nil || maker != i.ID {
		return err
	}
	return s.cfg.Imports.Files.Unpublish(i.ID, i.Name)
}

// publication is how staged content becomes visible.
type publication struct {
	caller domain.Caller
	ask    delegation.Request
	// scope and digest are the audience that the person confirmed.
	scope  commonv1.AudienceScope
	digest string
	// ready says whether the import is in the right state for this one.
	ready func(*domain.RepoImport) bool
	// keep runs in the same transaction. It may be nil.
	keep func(context.Context, domain.Store) error
}

// publishOrEnd publishes the import, and ends it if that will never work. It returns
// nil if the import is over, or not ready for this.
func (s *Service) publishOrEnd(ctx context.Context, id string, p publication) *delegation.Error {
	err := s.publish(ctx, id, p)
	var why *delegation.Error
	switch {
	case err == nil:
		return nil
	case asRefusal(err) != nil && asRefusal(err).Code == codeConsent:
		// The grant that it had reserved has ended, and never comes back.
		why = asRefusal(err)
	case asRefusal(err) != nil:
		return asRefusal(err)
	case errors.Is(err, domain.ErrRepoExist), errors.Is(err, domain.ErrAlreadyExists):
		why = nameTaken()
	case errors.Is(err, errNoContent):
		why = unavailable("The fetched content is no longer there.")
	default:
		return failed(ctx, "publish an import", err)
	}
	log.FromContext(ctx).Warn("import failed", "operation", id, "err", err)
	if _, err := s.end(ctx, id, domain.ImportFailed, why, p.keep); err != nil {
		return s.refusal(ctx, "end an import", err)
	}
	return nil
}

// publish makes the repository visible in one transaction, which also checks the
// audience and that nothing ended the import before.
func (s *Service) publish(ctx context.Context, id string, p publication) error {
	creator, err := s.creator(ctx, p.ask.Claim.Actor.ID)
	if err != nil {
		return err
	}
	name := ""
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		if s.overdue(i) {
			i.State, i.Phase, i.UpdatedAt, i.ErrorCode, i.ErrorMessage = domain.ImportExpired, "", s.cfg.Imports.Now(), 0, ""
			if err := tx.SaveImport(ctx, i); err != nil {
				return err
			}
			if err := s.cfg.Grants.Release(ctx, tx, i.GrantID, i.ID); err != nil {
				return err
			}
		}
		if i.Final() {
			if p.keep != nil {
				return p.keep(ctx, tx)
			}
			return nil
		}
		if !p.ready(i) {
			return nil
		}
		if refused := s.cfg.Gate.ConfirmAudienceIn(ctx, tx, p.caller, p.ask, p.scope, p.digest); refused != nil {
			return refused
		}
		if err := s.restage(ctx, tx, i); err != nil {
			return err
		}
		staged, ok, err := s.cfg.Imports.Files.Sealed(id)
		if err != nil {
			return err
		}
		if !ok {
			return errNoContent
		}
		if _, exists, err := s.cfg.Imports.Files.MadeBy(i.Name); err != nil {
			return err
		} else if exists {
			return domain.ErrRepoExist
		}
		if err := s.saveImported(ctx, tx, i, p, creator); err != nil {
			return err
		}
		if p.keep != nil {
			if err := p.keep(ctx, tx); err != nil {
				return err
			}
		}
		name = i.Name
		// Last, so that hardly anything can fail after it.
		return s.cfg.Imports.Files.Publish(staged, i.Name)
	})
	if err == nil {
		if name != "" {
			s.cfg.Forget(name)
			log.FromContext(ctx).Info("import published", "operation", id, "repo", name)
		}
		return nil
	}
	return s.settleImport(ctx, id, err)
}

// saveImported stores the repository of i.
func (s *Service) saveImported(ctx context.Context, tx domain.Store, i *domain.RepoImport, p publication, creator *string) error {
	repo := &domain.Repo{
		Name: i.Name, Description: i.Description, ProjectID: i.ProjectID, IdentityID: creator,
		Private: p.scope == commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM,
	}
	if i.GrantID != "" {
		g, err := tx.LockForgeGrant(ctx, i.GrantID)
		if err != nil {
			return err
		}
		var branches []string
		if i.DefaultBranch != "" {
			branches = []string{i.DefaultBranch}
		}
		if i.UpstreamBaseRef != "" && i.UpstreamBaseRef != i.DefaultBranch {
			branches = append(branches, i.UpstreamBaseRef)
		}
		s.track(repo, g, branches, nil, "")
	}
	if err := tx.CreateRepo(ctx, repo); err != nil {
		return err
	}
	if i.GrantID != "" {
		g, err := s.cfg.Grants.Bind(ctx, tx, pendingGrant(p.ask.Claim, i.GrantID, i.ProjectID, i.ID, true), repo.ID)
		if err != nil {
			return err
		}
		if i.UpstreamBaseRef != "" {
			if err := tx.SaveContribution(ctx, grants.Contribution(g, repo.ID, i.UpstreamBaseRef)); err != nil {
				return err
			}
		}
	}
	now := s.cfg.Imports.Now()
	if err := tx.SetMergeCeiling(ctx, domain.MergeCeilingChange{RepoID: repo.ID, Ceiling: i.Ceiling, At: now}); err != nil {
		return err
	}
	if err := tx.SetRepoOrigin(ctx, repo.ID, domain.RepoOrigin{Issuer: i.ActorIssuer, Subject: i.ActorSubject, Run: i.Run}); err != nil {
		return err
	}
	// Imported content counts as a use: no cleanup removes it, and nobody gets the
	// right to make the first push.
	if err := tx.MarkRepoUsed(ctx, repo.ID); err != nil {
		return err
	}
	use, err := tx.LockRepoUse(ctx, repo.ID)
	if err != nil {
		return err
	}
	i.State, i.Phase, i.ErrorCode, i.ErrorMessage = domain.ImportPublished, "", 0, ""
	i.Audience, i.AudienceDigest = int32(p.scope), p.digest
	i.RepoID, i.Revision, i.UpdatedAt, i.StagedUntil = repo.ID, use.Revision, now, time.Time{}
	return tx.SaveImport(ctx, i)
}

// settleImport finds out whether a publication was saved although its transaction
// reported cause. If not, the content goes back to where nobody can reach it.
func (s *Service) settleImport(ctx context.Context, id string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	published, name := false, ""
	err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		i, err := tx.LockImport(ctx, id)
		if err != nil {
			return err
		}
		name = i.Name
		if published = i.State == domain.ImportPublished; published {
			return nil
		}
		return s.restage(ctx, tx, i)
	})
	if err != nil {
		log.FromContext(ctx).Error("provisioning: the outcome of an import is unknown until it is tried again", "operation", id, "err", errors.Join(cause, err))
		refused := refuse(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN, "It is not known whether the import was published. Read it, or repeat the call with the same key.")
		refused.OperationID = id
		return refused
	}
	if published {
		s.cfg.Forget(name)
		return nil
	}
	return fmt.Errorf("publish: %w", cause)
}
