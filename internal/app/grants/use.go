package grants

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

// Use is one use of an active grant. Whoever asks says everything that it was
// decided with; nothing is filled in for them.
type Use struct {
	Grant string
	// Revision is the one the caller expects.
	Revision int64
	Action   domain.ForgeGrantAction
	// Issuer and Actor are who acts: the owner, or a Lead of the project if the
	// grant is for them too.
	Issuer string
	Actor  domain.Principal
	// ForgeRepoID is the repository on the forge that the action is about, as
	// domain.ForgeGrant.Target says, and RepoID the one in Combine.
	ForgeRepoID string
	RepoID      int64
	// Work is the ID that Enqueue gave, for work that waited.
	Work string
}

// Access is a use that was allowed. It ends with the function that got it.
type Access struct {
	Grant *domain.ForgeGrant
	// Forge acts with the token of the grant, with the context of the function.
	Forge domain.Forge
	// Repo is the repository as the forge showed it for this use. It is the fork if
	// the grant is for contributing through one, and Upstream is set then.
	Repo     domain.ForgeRepoInfo
	Upstream *domain.ForgeRepoInfo

	s       *Service
	origin  string
	token   domain.ForgeToken
	network func(env []string, rawURL string) ([]string, error)
	// public reads a public upstream if there is no grant.
	public func(context.Context) (*domain.ForgeRepoInfo, error)
}

// Git runs a git command for the repository.
func (a *Access) Git(ctx context.Context, call domain.ForgeGitCall) (string, error) {
	if call.Network == nil {
		call.Network = a.network
	}
	return a.s.cfg.Git.RunWithToken(ctx, a.origin, name(a.Repo.Ref), a.token, call)
}

// Check asks the forge again whether the repository still is what the grant is for.
// Do it after anything that took long, before its result counts.
func (a *Access) Check(ctx context.Context) error {
	if a.Grant == nil {
		up, err := a.public(ctx)
		if err == nil {
			a.Upstream = up
		}
		return err
	}
	repo, err := a.s.lookAt(ctx, a.Forge, a.Grant)
	if err != nil {
		return err
	}
	if a.Grant.Fork() {
		if a.Upstream, err = a.s.lookUpstream(ctx, a.Forge, a.Grant, repo); err != nil {
			return err
		}
	}
	a.Repo = *repo
	return nil
}

// goneError means that the grant must end. It is a refusal for the caller.
type goneError struct{ reason string }

func (e *goneError) Error() string { return e.reason }

// Run checks everything about the use and then calls do, with a context whose forge
// calls have the token. If anything can't be shown, do isn't called. It stops when
// the grant ends.
func (s *Service) Run(ctx context.Context, u Use, do func(context.Context, *Access) error) *delegation.Error {
	err := s.Do(ctx, u, do)
	return refusal(ctx, "use a grant", err)
}

// Do is Run, but returns the errors of do as they are.
func (s *Service) Do(ctx context.Context, u Use, do func(context.Context, *Access) error) error {
	g, refused := s.allow(ctx, u)
	if refused != nil {
		return refused
	}
	return s.with(ctx, g, credentials.Request{
		Action: string(u.Action), Work: u.Work,
		Check: s.recheck(ctx, u.Grant, func(now *domain.ForgeGrant) *delegation.Error { return u.check(now) }),
	}, do)
}

// Enqueue records a write that will use the grant later, together with within. When
// it runs, Run with the ID in Use.Work checks everything again.
func (s *Service) Enqueue(ctx context.Context, u Use, within func(domain.Store) error) (string, *delegation.Error) {
	g, refused := s.allow(ctx, u)
	if refused != nil {
		return "", refused
	}
	c, err := s.cfg.Store.LockForgeCredential(ctx, g.Credential)
	if err != nil {
		return "", refusal(ctx, "read a credential", err)
	}
	id, err := s.cfg.Credentials.Enqueue(ctx, credentials.Request{
		Credential: g.Credential, Action: string(u.Action), Repository: g.Scope, Revision: c.Revision,
		Check: s.recheck(ctx, u.Grant, func(now *domain.ForgeGrant) *delegation.Error { return u.check(now) }),
	}, func(tx domain.Store, _ *domain.ForgeCredential) error {
		if within == nil {
			return nil
		}
		return within(tx)
	})
	return id, refusal(ctx, "queue a use of a grant", err)
}

// check compares the use with the grant.
func (u Use) check(g *domain.ForgeGrant) *delegation.Error {
	owner := u.Issuer == g.Owner.Issuer && u.Actor == person(g)
	switch {
	case g.State != domain.GrantActive || !g.Allows(u.Action) || u.ForgeRepoID == "" || u.ForgeRepoID != g.Target(u.Action) || u.RepoID == 0 || u.RepoID != g.RepoID,
		!owner && (g.Eligibility != domain.GrantProjectLeads || u.Issuer != delegation.AgentIssuer || u.Actor.Kind != domain.PrincipalAgent):
		return notUsable()
	case u.Revision != g.Revision:
		return refuse(codeConfirmation, "The access to the repository on the forge was changed. Confirm it again.")
	}
	return nil
}

// recheck reads the grant again in the transaction that gives the token out.
func (s *Service) recheck(ctx context.Context, id string, ok func(*domain.ForgeGrant) *delegation.Error) func(domain.Store, *domain.ForgeCredential) error {
	return func(tx domain.Store, c *domain.ForgeCredential) error {
		g, err := tx.LockForgeGrant(ctx, id)
		if errors.Is(err, domain.ErrNotFound) || err == nil && g.Credential != c.ID {
			return notUsable()
		}
		if err != nil {
			return err
		}
		if refused := ok(g); refused != nil {
			return refused
		}
		return nil
	}
}

// allow makes every check that doesn't need the forge.
func (s *Service) allow(ctx context.Context, u Use) (*domain.ForgeGrant, *delegation.Error) {
	if s == nil {
		return nil, notHere()
	}
	g, err := s.cfg.Store.LockForgeGrant(ctx, u.Grant)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, notUsable()
	}
	if err != nil {
		return nil, failed(ctx, "read a grant", err)
	}
	if refused := u.check(g); refused != nil {
		return nil, refused
	}
	if refused := s.standing(ctx, g); refused != nil {
		return nil, refused
	}
	repo, err := s.cfg.Store.GetRepoByID(ctx, g.RepoID)
	switch {
	case errors.Is(err, domain.ErrRepoNotFound), errors.Is(err, domain.ErrNotFound), err == nil && repo.ProjectID != g.ProjectID:
		return nil, notUsable()
	case err != nil:
		return nil, failed(ctx, "read a repository", err)
	}
	if u.Actor != person(g) {
		switch err := domain.CheckProjectLead(ctx, s.cfg.Leads, u.Actor, g.ProjectID); {
		case errors.Is(err, domain.ErrProjectLeadsUnavailable):
			log.FromContext(ctx).Warn("cannot check who is a Lead", "err", err)
			return nil, refuse(codeUnavailable, "Combine can't check who is a Lead of the project now. Try again.")
		case err != nil:
			return nil, notUsable()
		}
	}
	if u.Action == domain.GrantMerge {
		return g, s.mayMerge(ctx, repo, u.Actor)
	}
	return g, nil
}

// mayMerge applies the merge policy of the repository: a grant never passes it.
func (s *Service) mayMerge(ctx context.Context, repo *domain.Repo, actor domain.Principal) *delegation.Error {
	denied := refuse(codeMergePolicy, "The merge policy of the repository doesn't allow this.")
	switch {
	case repo.MergeCeiling == domain.MergeCeilingUpstream:
		return denied
	case repo.MergeCeiling == domain.MergeCeilingHuman && actor.Kind != domain.PrincipalUser:
		return denied
	}
	return nil // allow has checked that the agent is a Lead now
}

// standing requires that the owner is in the team and the team has the project.
func (s *Service) standing(ctx context.Context, g *domain.ForgeGrant) *delegation.Error {
	refused := s.cfg.Gate.Member(ctx, person(g), g.TeamID, g.ProjectID)
	if refused != nil && refused.Code == codeDenied {
		if _, err := s.end(ctx, g.ID, domain.GrantInvalidated, reasonLeft, nil); err != nil {
			return failed(ctx, "end a grant", err)
		}
		return notUsable()
	}
	return refused
}

// with calls do with the token of g, once the forge showed that the repository still
// is what the grant is for. If not, the grant ends.
func (s *Service) with(ctx context.Context, g *domain.ForgeGrant, r credentials.Request, do func(context.Context, *Access) error) error {
	return s.use(ctx, g, r, func(ctx context.Context, a *Access) error {
		if err := a.Check(ctx); err != nil {
			return err
		}
		return do(ctx, a)
	})
}

// use calls do with the token of g. If do finds that the grant is over, it ends.
func (s *Service) use(ctx context.Context, g *domain.ForgeGrant, r credentials.Request, do func(context.Context, *Access) error) error {
	c, err := s.cfg.Store.LockForgeCredential(ctx, g.Credential)
	if errors.Is(err, domain.ErrNotFound) {
		return notUsable()
	}
	if err != nil {
		return err
	}
	forge, err := s.cfg.Forge(g.Provider)
	if err != nil {
		return err
	}
	a := &Access{Grant: g, Forge: forge, s: s}
	if s.cfg.Network != nil {
		if a.network, err = s.cfg.Network(ctx); err != nil {
			return err
		}
	}
	r.Credential, r.Repository, r.Revision = g.Credential, g.Scope, c.Revision
	// The reason is kept here, because what do returns may lose its type.
	var gone *goneError
	err = s.cfg.Credentials.Use(ctx, r, func(ctx context.Context, origin string, token domain.ForgeToken) error {
		a.origin, a.token = origin, token
		err := do(domain.WithForgeToken(ctx, token), a)
		errors.As(err, &gone)
		return err
	})
	if gone != nil {
		if _, err := s.end(ctx, g.ID, domain.GrantInvalidated, gone.reason, unverified(ctx, gone.reason)); err != nil {
			return err
		}
		if slices.Contains(confirmAgain, gone.reason) {
			return refuse(codeConfirmation, "The repository on the forge is no longer what the person confirmed. They must give access again.")
		}
		return notUsable()
	}
	return err
}

// The reasons that Combine ends a grant with. The person reads them.
const (
	reasonExpired    = "It was not used for a repository in time."
	reasonLeft       = "Its owner is no longer in the team, or the project moved to another team."
	reasonToken      = "The forge no longer accepts the token."
	reasonNoAccess   = "The token can no longer reach the repository, or the repository is gone."
	reasonMoved      = "The repository has another owner on the forge now."
	reasonVisibility = "The visibility of the repository changed on the forge."
	reasonNoRepo     = "The repository in Combine is gone, or belongs to another project now."
	reasonNoToken    = "The stored token is gone."
	reasonUnknown    = "The forge didn't say whether it created the repository, and it was not found."
)

// lookAt returns the repository of g as the forge shows it now. The error is a
// goneError if the grant must end, or a refusal.
func (s *Service) lookAt(ctx context.Context, forge domain.Forge, g *domain.ForgeGrant) (*domain.ForgeRepoInfo, error) {
	repo, err := forge.GetRepoByID(ctx, s.host(g), g.ForgeRepoID)
	if err != nil {
		return nil, forgeError(ctx, err)
	}
	owner, _, _ := strings.Cut(g.Name, "/")
	switch {
	case repo.ID != g.ForgeRepoID:
		return nil, &goneError{reasonNoAccess}
	case !strings.EqualFold(repo.Ref.Owner, owner):
		return nil, &goneError{reasonMoved}
	case repo.Visibility != g.Visibility:
		return nil, &goneError{reasonVisibility}
	case writes(g) && !repo.CanPush:
		return nil, &goneError{reasonNoAccess}
	}
	return repo, nil
}

// writes reports whether g allows something that needs the right to push.
func writes(g *domain.ForgeGrant) bool {
	return g.Allows(domain.GrantPushBranch) || g.Allows(domain.GrantMerge)
}

func (s *Service) host(g *domain.ForgeGrant) string {
	t, _ := s.target(g.Provider, g.Scope)
	return t.Ref.Host
}

// forgeError says what an error of a forge call means for the grant.
func forgeError(ctx context.Context, err error) error {
	var denied *domain.ForgeRefusedError
	switch {
	case ctx.Err() != nil:
		// The grant may have ended, which stops the call.
		return refuse(codeUnavailable, "The call was cut off.")
	case errors.Is(err, domain.ErrForgeRepoNotFound):
		return &goneError{reasonNoAccess}
	case errors.As(err, &denied) && denied.Reason == domain.ForgeRefusedToken:
		return &goneError{reasonToken}
	case errors.As(err, &denied) && denied.Reason == domain.ForgeRefusedMissing:
		return &goneError{reasonNoAccess}
	case errors.Is(err, domain.ErrForgeAccessDenied):
		return consent("The token may not read the repository.")
	}
	log.FromContext(ctx).Warn("a forge can't be asked about a repository", "err", err)
	return refuse(codeUnavailable, "The forge can't be asked now. Try again.")
}

// Active returns the oldest grant of a repository that allows an action.
func (s *Service) Active(ctx context.Context, repoID int64, a domain.ForgeGrantAction) (*domain.ForgeGrant, error) {
	if s == nil {
		return nil, domain.ErrGrantNeeded
	}
	list, err := s.cfg.Store.ListRepoForgeGrants(ctx, repoID)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(list, func(g *domain.ForgeGrant) bool { return g.Allows(a) }); i >= 0 {
		return list[i], nil
	}
	return nil, domain.ErrGrantNeeded
}

// Sync calls do with the access for syncing a repository. The owner of the grant is
// who acts, because they let Combine do it again and again.
func (s *Service) Sync(ctx context.Context, repoID int64, do func(context.Context, *Access) error) error {
	g, err := s.Active(ctx, repoID, domain.GrantSync)
	if err != nil {
		return err
	}
	return s.Do(ctx, Use{
		Grant: g.ID, Revision: g.Revision, Action: domain.GrantSync, Issuer: g.Owner.Issuer, Actor: person(g),
		ForgeRepoID: g.Target(domain.GrantSync), RepoID: repoID,
	}, do)
}

// Check looks at all grants once: it ends those that are over, and deletes tokens
// that are left.
func (s *Service) Check(ctx context.Context) {
	logger := log.FromContext(ctx)
	list, err := s.cfg.Store.ListOpenForgeGrants(ctx)
	if err != nil {
		if ctx.Err() == nil {
			logger.Error("cannot list grants", "err", err)
		}
		return
	}
	refreshed := false
	for _, g := range list {
		if ctx.Err() != nil {
			return
		}
		if !g.Live() {
			s.mu.Lock()
			delete(s.asked, g.ID)
			s.mu.Unlock()
			s.dispose(ctx, g)
			continue
		}
		if s.cfg.Gate.MemberNow(ctx, person(g), g.TeamID, g.ProjectID) != nil && !refreshed {
			refreshed = true
			if err := s.cfg.Gate.Refresh(ctx); err != nil {
				logger.Warn("cannot refresh the teams from Hive", "err", err)
			}
		}
		reason, err := s.over(ctx, g)
		if err != nil {
			logger.Error("cannot check a grant", "grant", g.ID, "err", err)
			continue
		}
		if reason == "" {
			s.askForge(ctx, g)
			continue
		}
		if _, err := s.endIf(ctx, g.ID, domain.GrantInvalidated, reason, func(now *domain.ForgeGrant) bool {
			return now.Revision == g.Revision && now.Operation == g.Operation
		}, nil); err != nil {
			logger.Error("cannot end a grant", "grant", g.ID, "err", err)
		}
	}
}

// over returns why a grant must end, by what Combine and Hive know.
func (s *Service) over(ctx context.Context, g *domain.ForgeGrant) (string, error) {
	now := s.cfg.Now()
	if g.Overdue(now) {
		return reasonExpired, nil
	}
	if g.State == domain.GrantPending && g.Operation != "" {
		reserved, err := s.reserved(ctx, g, now)
		if err != nil {
			return "", err
		}
		if !reserved {
			return reasonExpired, nil
		}
	}
	if refused := s.cfg.Gate.MemberNow(ctx, person(g), g.TeamID, g.ProjectID); refused != nil && refused.Code == codeDenied {
		return reasonLeft, nil
	}
	if g.State == domain.GrantActive {
		repo, err := s.cfg.Store.GetRepoByID(ctx, g.RepoID)
		if errors.Is(err, domain.ErrRepoNotFound) || errors.Is(err, domain.ErrNotFound) || err == nil && repo.ProjectID != g.ProjectID {
			return reasonNoRepo, nil
		}
		if err != nil {
			return "", err
		}
	}
	c, err := s.cfg.Store.LockForgeCredential(ctx, g.Credential)
	if errors.Is(err, domain.ErrNotFound) || err == nil && c.State == domain.CredentialEnded {
		return reasonNoToken, nil
	}
	return "", err
}

// reserved reports whether what reserved a pending grant may still finish.
func (s *Service) reserved(ctx context.Context, g *domain.ForgeGrant, now time.Time) (bool, error) {
	if !g.Import {
		return now.Before(g.PendingUntil.Add(domain.GrantPendingTime)), nil
	}
	i, err := s.cfg.Store.LockImport(ctx, g.Operation)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil && !i.Final(), err
}

// askForge checks now and then that the token still reaches the same repository.
func (s *Service) askForge(ctx context.Context, g *domain.ForgeGrant) {
	if g.ForgeRepoID == "" {
		return
	}
	s.mu.Lock()
	due := s.cfg.Now().Sub(s.asked[g.ID]) >= s.cfg.ForgeEvery
	if due {
		s.asked[g.ID] = s.cfg.Now()
	}
	s.mu.Unlock()
	if !due {
		return
	}
	var seen *Access
	err := s.with(ctx, g, credentials.Request{Action: string(g.Actions[0]), Look: true, Check: s.recheck(ctx, g.ID, func(now *domain.ForgeGrant) *delegation.Error {
		if !now.Live() {
			return notUsable()
		}
		return nil
	})}, func(_ context.Context, a *Access) error {
		seen = a
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			log.FromContext(ctx).Info("a grant can't be checked with its forge", "grant", g.ID, "err", err)
		}
		return
	}
	s.renamed(ctx, g, seen)
}

// Watch checks all grants again and again until ctx ends.
func (s *Service) Watch(ctx context.Context) {
	t := time.NewTicker(s.cfg.Every)
	defer t.Stop()
	for {
		s.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
