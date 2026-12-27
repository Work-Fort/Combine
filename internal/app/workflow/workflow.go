// Package workflow publishes branches, opens pull requests and merges for the work
// items of a workflow (workfort/combine/v1/workflow_action.proto). Every call is a
// durable operation: who acts, the target and the exact commit are stored before
// anything is written, and all of it is checked again right before the write.
//
// After a lost answer nobody knows whether a write happened. Then the operation is
// unknown, and the only thing that is done for it is to look for what it asked for.
package workflow

import (
	"context"
	"errors"
	"sync"
	"time"

	"charm.land/log/v2"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	codeInvalid      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeUnavailable  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	codeConsent      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	codeConfirmation = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	codeMergePolicy  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
	codeNameTaken    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN
	codeUnknown      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	codeConflict     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	codeHead         = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED
	codeStale        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE
)

// runTime bounds one attempt. It is less than Config.Settle.
const runTime = 90 * time.Second

// Config is what a Service works with.
type Config struct {
	Store   domain.Store
	Gate    *delegation.Gate
	Grants  *grants.Service
	Backend *backend.Backend

	// Now is the clock. Wait is how long a call waits for its operation before it
	// answers that it goes on, Settle after what time a write whose answer was lost
	// can't arrive any more, and Every how often Watch looks at what is open. All have
	// defaults.
	Now    func() time.Time
	Wait   time.Duration
	Settle time.Duration
	Every  time.Duration
}

// Service runs the operations. A nil *Service refuses all.
type Service struct {
	cfg Config
	// ctx ends when the server stops.
	ctx context.Context

	mu sync.Mutex
	// running has the operations that run or wait now, by ID, and repos a lock for each
	// repository: its operations run one after another.
	running map[string]chan struct{}
	repos   map[int64]*sync.Mutex
	wg      sync.WaitGroup
}

// New returns a Service that runs operations until ctx ends.
func New(ctx context.Context, cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait <= 0 {
		cfg.Wait = 20 * time.Second
	}
	if cfg.Settle <= 0 {
		cfg.Settle = 2 * time.Minute
	}
	if cfg.Every <= 0 {
		cfg.Every = 20 * time.Second
	}
	return &Service{cfg: cfg, ctx: ctx, running: make(map[string]chan struct{}), repos: make(map[int64]*sync.Mutex)}
}

type contextKey struct{}

// WithContext returns a copy of ctx with s attached.
func WithContext(ctx context.Context, s *Service) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the Service in ctx, or nil.
func FromContext(ctx context.Context) *Service {
	s, _ := ctx.Value(contextKey{}).(*Service)
	return s
}

func refuse(code commonv1.ProvisioningErrorCode, message string) *delegation.Error {
	return &delegation.Error{Code: code, Message: message}
}

func invalid(message string) *delegation.Error { return refuse(codeInvalid, message) }

func consent(message string) *delegation.Error { return refuse(codeConsent, message) }

func later(message string) *delegation.Error {
	return &delegation.Error{Code: codeUnavailable, Message: message, Retryable: true}
}

func (s *Service) notHere() *delegation.Error {
	if s == nil || s.cfg.Backend == nil {
		return refuse(codeUnavailable, "This server can't act for workflows.")
	}
	return nil
}

// refusal says what err means for the caller, and logs what they don't get to see.
func refusal(ctx context.Context, what string, err error) *delegation.Error {
	var refused *delegation.Error
	var moved *domain.HeadMovedError
	var mismatch *domain.ForgePRHeadMismatchError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &refused):
		return refused
	case errors.As(err, &moved):
		return headChanged(moved.Actual)
	case errors.As(err, &mismatch):
		return headChanged(mismatch.Actual)
	case errors.Is(err, domain.ErrProjectLeadsUnavailable):
		return later("Combine can't check who is a Lead of the project now. Try again.")
	case errors.Is(err, domain.ErrMergeCeiling):
		return &delegation.Error{
			Code: codeMergePolicy, Message: err.Error(),
			Retryable: errors.Is(err, domain.ErrReviewNeeded) || errors.Is(err, domain.ErrChecksNeeded),
		}
	case errors.Is(err, domain.ErrTargetChanged):
		return refuse(codeConfirmation, "The pull request has another target branch now. Confirm it again.")
	case errors.Is(err, domain.ErrForgePRNotMergeable):
		return &delegation.Error{Code: codeMergePolicy, Message: "The pull request can't be merged now: " + err.Error(), Retryable: true}
	case errors.Is(err, domain.ErrForgePRMergeMethodNotAllowed), errors.Is(err, domain.ErrInvalidForgePRRequest), errors.Is(err, domain.ErrUnsupported):
		return invalid(err.Error())
	case errors.Is(err, domain.ErrForgeAccessDenied):
		return consent("The account that gave the access may not do this on the forge.")
	case errors.Is(err, domain.ErrForgeNotFound), errors.Is(err, domain.ErrNotFound):
		return invalid("There is no such branch or pull request, or it can't be read.")
	}
	log.FromContext(ctx).Error("workflow actions: cannot "+what, "err", err)
	return later("Combine can't do this now. Try again.")
}

func headChanged(now string) *delegation.Error {
	return &delegation.Error{Code: codeHead, Message: "The branch is at another commit than the one that was reviewed.", HeadSHA: now}
}

func callerOf(a *domain.WorkflowAction) domain.Caller {
	return domain.Caller{
		Subject: a.CallerID, Username: a.Caller.Username, Scopes: a.Caller.Scopes, AuthMethod: a.Caller.AuthMethod,
		Type: a.Caller.Type, Principal: a.Caller.Principal,
	}
}

// repo returns a repository that a workflow may be about. Without a project nobody can
// act for its team, and that is the same answer as for an unknown one.
func (s *Service) repo(ctx context.Context, id int64) (*domain.Repo, *delegation.Error) {
	repo, err := s.cfg.Store.GetRepoByID(ctx, id)
	switch {
	case errors.Is(err, domain.ErrRepoNotFound), errors.Is(err, domain.ErrNotFound), err == nil && repo.ProjectID == "":
		return nil, delegation.Denied("no such repository, or it has no project")
	case err != nil:
		return nil, refusal(ctx, "read a repository", err)
	}
	return repo, nil
}

func (s *Service) ask(j job, repo *domain.Repo) delegation.Request {
	return delegation.Request{Operation: j.operation(), Claim: j.base().claim, ProjectID: repo.ProjectID, Target: repo.Name}
}

// call does what every route does: it checks who calls and for whom, and then starts
// the operation, or finds the one with the same key. The answer has its state then.
func (s *Service) call(ctx context.Context, caller domain.Caller, req proto.Message) (*domain.WorkflowAction, *delegation.Error) {
	if refused := s.notHere(); refused != nil {
		return nil, refused
	}
	j, refused := parse(req)
	if refused != nil {
		return nil, refused
	}
	b := j.base()
	repo, refused := s.repo(ctx, b.repoID)
	if refused != nil {
		return nil, refused
	}
	grant, refused := s.cfg.Gate.Authorize(ctx, caller, s.ask(j, repo))
	if refused != nil {
		return nil, refused
	}
	hash, err := delegation.RequestHash(req, "idempotency_key")
	if err != nil {
		return nil, invalid("The body is not a valid request for this call.")
	}
	raw, err := wire.Marshal(req)
	if err != nil {
		return nil, invalid("The body is not a valid request for this call.")
	}
	now := s.cfg.Now()
	a := &domain.WorkflowAction{
		ID: uuid.NewString(), ProvisioningKey: domain.ProvisioningKey{
			CallerID: caller.Subject, ActorIssuer: b.claim.Issuer, ActorSubject: b.claim.Actor.ID, TeamID: b.claim.TeamID,
			Operation: j.operation().Permission, Key: b.key,
		},
		RequestHash: hash, Request: string(raw), RepoID: b.repoID, GrantID: b.grant,
		Caller: domain.ImportCaller{
			Username: caller.Username, Scopes: caller.Scopes, AuthMethod: caller.AuthMethod, Type: caller.Type, Principal: caller.Principal,
		},
		State: domain.WorkflowActionPending, CreatedAt: now, UpdatedAt: now,
	}

	old, err := s.cfg.Store.FindWorkflowAction(ctx, a.ProvisioningKey)
	if errors.Is(err, domain.ErrNotFound) {
		// What is refused here has changed nothing, and doesn't use the key up.
		if refused := s.reserve(domain.WithCaller(ctx, grant.Actor), j, repo, a); refused == nil {
			return s.wait(ctx, a.ID)
		} else if old, err = s.cfg.Store.FindWorkflowAction(ctx, a.ProvisioningKey); errors.Is(err, domain.ErrNotFound) {
			return nil, refused
		}
	}
	if err != nil {
		return nil, refusal(ctx, "read an operation", err)
	}
	if old.RequestHash != a.RequestHash {
		return nil, refuse(codeConflict, "This key was used for another request.")
	}
	return s.replay(ctx, old)
}

// reserve makes every check that doesn't need the forge, and stores the operation.
func (s *Service) reserve(ctx context.Context, j job, repo *domain.Repo, a *domain.WorkflowAction) *delegation.Error {
	if err := j.check(ctx, s, repo); err != nil {
		return refusal(ctx, "check a request", err)
	}
	store := func(tx domain.Store) error {
		ok, err := tx.ReserveWorkflowAction(ctx, a)
		if err == nil && !ok {
			return refuse(codeConflict, "This key is in use.")
		}
		return err
	}
	use := j.base().use
	if use == nil {
		return refusal(ctx, "store an operation", store(s.cfg.Store))
	}
	// Watch must not start it before it is complete.
	defer s.hold(a.ID)()
	work, refused := s.cfg.Grants.Enqueue(ctx, *use, store)
	if refused != nil {
		return refused
	}
	// Until this is stored, the operation would make a new use of the grant. That is
	// checked just the same.
	a.Work = work
	return refusal(ctx, "store an operation", s.cfg.Store.SaveWorkflowAction(ctx, a))
}

// replay answers a repeated call. What may still succeed goes on.
func (s *Service) replay(ctx context.Context, old *domain.WorkflowAction) (*domain.WorkflowAction, *delegation.Error) {
	if old.State == domain.WorkflowActionFailed && old.Retryable {
		err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
			now, err := tx.GetWorkflowAction(ctx, old.ID)
			if err != nil || now.State != domain.WorkflowActionFailed || !now.Retryable {
				return err
			}
			now.State, now.Work, now.UpdatedAt = domain.WorkflowActionPending, "", s.cfg.Now()
			now.ErrorCode, now.ErrorMessage, now.ErrorHead, now.Retryable = 0, "", "", false
			return tx.SaveWorkflowAction(ctx, now)
		})
		if err != nil {
			return nil, refusal(ctx, "start an operation again", err)
		}
		return s.wait(ctx, old.ID)
	}
	if old.Open() {
		return s.wait(ctx, old.ID)
	}
	return old, failure(old)
}

// failure returns the refusal that an operation ended with, or that nobody knows its
// outcome yet.
func failure(a *domain.WorkflowAction) *delegation.Error {
	code := commonv1.ProvisioningErrorCode(a.ErrorCode)
	switch {
	case a.State == domain.WorkflowActionUnknown, a.State == domain.WorkflowActionFailed && code == codeUnknown:
		return &delegation.Error{Code: codeUnknown, Message: "The forge didn't answer whether this happened. Combine looks for it.", OperationID: a.ID}
	case a.State == domain.WorkflowActionFailed:
		return &delegation.Error{Code: code, Message: a.ErrorMessage, HeadSHA: a.ErrorHead, Retryable: a.Retryable}
	}
	return nil
}

// wait starts an operation, if it doesn't run yet, and waits a while for its end.
func (s *Service) wait(ctx context.Context, id string) (*domain.WorkflowAction, *delegation.Error) {
	done := s.start(id)
	t := time.NewTimer(s.cfg.Wait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
	a, err := s.cfg.Store.GetWorkflowAction(context.WithoutCancel(ctx), id)
	if err != nil {
		return nil, refusal(ctx, "read an operation", err)
	}
	return a, failure(a)
}

// start runs an operation in the background. The channel closes when that ends.
func (s *Service) start(id string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if done := s.running[id]; done != nil {
		return done
	}
	done := make(chan struct{})
	s.running[id] = done
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, id)
			s.mu.Unlock()
			close(done)
		}()
		s.run(id)
	}()
	return done
}

// hold keeps an operation from starting until the returned function is called.
func (s *Service) hold(id string) func() {
	done := make(chan struct{})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running[id] = done
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, id)
		close(done)
	}
}

func (s *Service) lock(repoID int64) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.repos[repoID]
	if m == nil {
		m = &sync.Mutex{}
		s.repos[repoID] = m
	}
	return m
}

// attempt is one run of an operation.
type attempt struct {
	s    *Service
	a    *domain.WorkflowAction
	repo *domain.Repo
	// actor is the ID of whoever acts, and claim what the request says about them.
	actor string
	claim delegation.Claim
}

// write keeps the record of the write of an attempt. That it is sent is stored before
// it is, so that a crash can't hide it.
func (t *attempt) write(ctx context.Context) backend.Write {
	save := context.WithoutCancel(ctx)
	return backend.Write{
		Sent: func(base string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			// The checks on the forge took a while.
			if refused := t.s.cfg.Gate.StillLead(ctx, t.claim, t.repo.ProjectID); refused != nil {
				return refused
			}
			t.a.SentAt, t.a.BaseSHA, t.a.UpdatedAt = t.s.cfg.Now(), base, t.s.cfg.Now()
			err := t.s.cfg.Store.SaveWorkflowAction(save, t.a)
			if err != nil {
				t.a.SentAt, t.a.BaseSHA = time.Time{}, ""
			}
			return err
		},
		Refused: t.settled,
	}
}

func (t *attempt) settled() { t.a.SentAt, t.a.BaseSHA = time.Time{}, "" }

func (s *Service) run(id string) {
	ctx, cancel := context.WithTimeout(s.ctx, runTime)
	defer cancel()
	a, err := s.cfg.Store.GetWorkflowAction(ctx, id)
	if err != nil {
		log.FromContext(ctx).Error("workflow actions: cannot read an operation", "operation", id, "err", err)
		return
	}
	m := s.lock(a.RepoID)
	m.Lock()
	defer m.Unlock()
	// The wait for the others doesn't count, and they may have changed this one.
	ctx, cancel = context.WithTimeout(s.ctx, runTime)
	defer cancel()
	if a, err = s.cfg.Store.GetWorkflowAction(ctx, id); err != nil || !a.Open() {
		return
	}
	t := &attempt{s: s, a: a}
	var out proto.Message
	req, err := newRequest(a.Operation)
	if err == nil {
		err = wire.Unmarshal([]byte(a.Request), req)
	}
	if err == nil {
		if j, refused := parse(req); refused != nil {
			err = refused
		} else {
			out, err = t.do(ctx, j)
		}
	}
	if s.ctx.Err() != nil && err != nil && a.SentAt.IsZero() {
		return // the server stops, and the next one goes on
	}
	t.finish(ctx, out, err)
}

func (t *attempt) do(ctx context.Context, j job) (proto.Message, error) {
	s, b := t.s, j.base()
	t.actor, t.claim = b.claim.Actor.ID, b.claim
	if !t.a.SentAt.IsZero() && b.use != nil {
		return t.find(ctx, j)
	}
	repo, refused := s.repo(ctx, t.a.RepoID)
	if refused != nil {
		return nil, refused
	}
	t.repo = repo
	grant, refused := s.cfg.Gate.Again(ctx, callerOf(t.a), s.ask(j, repo))
	if refused != nil {
		return nil, refused
	}
	ctx = domain.WithCaller(ctx, grant.Actor)
	if err := j.check(ctx, s, repo); err != nil {
		return nil, err
	}
	t.a.State, t.a.UpdatedAt = domain.WorkflowActionRunning, s.cfg.Now()
	if err := s.cfg.Store.SaveWorkflowAction(ctx, t.a); err != nil {
		return nil, err
	}
	if b.use == nil {
		return j.do(ctx, t, nil)
	}
	use := *b.use
	use.Work = t.a.Work
	var out proto.Message
	var err error
	refused = s.cfg.Grants.Run(ctx, use, func(ctx context.Context, access *grants.Access) error {
		if err = sameAccount(ctx, access); err == nil {
			out, err = j.do(ctx, t, access)
		}
		return keep(err)
	})
	switch {
	case refused != nil && err == nil:
		return nil, refused // it never came to it, or the grant is over
	case err != nil:
		return nil, err
	}
	return out, j.after(ctx, t)
}

// keep hides an error from the grant, which has no use for it. It must only see that the
// grant is over, and that comes from itself.
func keep(err error) error {
	if err == nil {
		return nil
	}
	return refuse(codeUnavailable, "The action failed.")
}

// sameAccount requires that the token still belongs to the account that the person
// showed.
func sameAccount(ctx context.Context, a *grants.Access) error {
	account, err := a.Forge.GetAccount(ctx, a.Repo.Ref)
	if err != nil {
		return err
	}
	if account.ID != a.Grant.AccountID {
		return consent("The access belongs to another account now.")
	}
	return nil
}

// find looks for a write whose answer was lost. It writes nothing. Once the time to
// arrive is over, a write that isn't there didn't happen.
func (t *attempt) find(ctx context.Context, j job) (proto.Message, error) {
	s, use := t.s, *j.base().use
	settled := !s.cfg.Now().Before(t.a.SentAt.Add(s.cfg.Settle))
	if repo, err := s.cfg.Store.GetRepoByID(ctx, t.a.RepoID); err == nil {
		t.repo = repo
	} else {
		t.repo = &domain.Repo{ID: t.a.RepoID}
	}
	var out proto.Message
	err := errors.New("not asked")
	refused := s.cfg.Grants.Run(ctx, use, func(ctx context.Context, access *grants.Access) error {
		out, err = j.find(ctx, t, access)
		return keep(err)
	})
	switch {
	case refused == nil && out != nil:
		return out, j.after(ctx, t)
	case refused == nil && err == nil && settled:
		t.settled()
		return nil, later("The forge didn't answer, and it did not happen. Try again.")
	case refused != nil && err != nil && errors.As(err, new(*domain.HeadMovedError)):
		t.settled() // it can't happen any more
		return nil, err
	case refused != nil && settled && refused.Code != codeUnavailable:
		// Nobody may look any more. It stays unknown for good.
		t.settled()
		return nil, refuse(codeUnknown, "The forge didn't answer whether this happened, and the access to look for it is gone.")
	}
	return nil, errors.New("not found yet")
}

// finish stores how an attempt ended.
func (t *attempt) finish(ctx context.Context, out proto.Message, err error) {
	a := t.a
	ctx = context.WithoutCancel(ctx)
	logger := log.FromContext(ctx).With("audit", "workflow_action", "operation", a.Operation, "operation_id", a.ID, "caller", a.CallerID,
		"actor_issuer", a.ActorIssuer, "actor", a.ActorSubject, "repo_id", a.RepoID, "grant", a.GrantID)
	a.UpdatedAt = t.s.cfg.Now()
	if err == nil {
		var raw []byte
		if raw, err = wire.Marshal(out); err == nil {
			a.State, a.Result, a.SentAt = domain.WorkflowActionSucceeded, string(raw), time.Time{}
			a.ErrorCode, a.ErrorMessage, a.ErrorHead, a.Retryable = 0, "", "", false
			logger.Info("workflow action succeeded")
		}
	}
	if err != nil {
		if a.SentAt.IsZero() {
			refused := refusal(ctx, "run an operation", err)
			a.State, a.ErrorCode, a.ErrorMessage, a.ErrorHead = domain.WorkflowActionFailed, int32(refused.Code), refused.Message, refused.HeadSHA
			a.Retryable = refused.Retryable || refused.Code == codeUnavailable
		} else {
			a.State, a.ErrorCode = domain.WorkflowActionUnknown, int32(codeUnknown)
		}
		logger.Warn("workflow action did not succeed", "state", a.State, "code", commonv1.ProvisioningErrorCode(a.ErrorCode), "err", err)
	}
	if err := t.s.cfg.Store.SaveWorkflowAction(ctx, a); err != nil {
		// Watch finds it as it was before, and looks at what happened.
		logger.Error("cannot store how a workflow action ended", "err", err)
	}
}

// Check goes on with everything that is open: what a server left when it stopped, and
// what has to be looked for.
func (s *Service) Check(ctx context.Context) {
	open, err := s.cfg.Store.ListOpenWorkflowActions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.FromContext(ctx).Error("workflow actions: cannot list what is open", "err", err)
		}
		return
	}
	for _, a := range open {
		s.start(a.ID)
	}
}

// Recover prepares what an earlier server left. Call it once before Watch and before
// any call.
func (s *Service) Recover(ctx context.Context) error {
	open, err := s.cfg.Store.ListOpenWorkflowActions(ctx)
	if err != nil {
		return err
	}
	for _, a := range open {
		if a.Work != "" {
			// The queue of that server is gone. The next use is checked anew.
			a.Work = ""
			if err := s.cfg.Store.SaveWorkflowAction(ctx, a); err != nil {
				return err
			}
		}
	}
	return nil
}

// Watch calls Check again and again until ctx ends, and then waits for what runs. The
// context of New must end too.
func (s *Service) Watch(ctx context.Context) {
	t := time.NewTicker(s.cfg.Every)
	defer t.Stop()
	for {
		s.Check(ctx)
		select {
		case <-ctx.Done():
			s.Close()
			return
		case <-t.C:
		}
	}
}

// Close waits for what runs. The context of New must have ended.
func (s *Service) Close() {
	<-s.ctx.Done()
	s.wg.Wait()
}
