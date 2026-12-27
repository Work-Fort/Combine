package grants

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// createTimeout bounds creating a repository, also when the client is gone.
	createTimeout = time.Minute
	// createLost is how long a repository that may have been created is looked for.
	createLost = 10 * time.Minute
	// clockSkew is how much the clock of a forge may differ.
	clockSkew = 2 * time.Minute
)

// Pending is the use of a pending grant for a new repository in Combine.
type Pending struct {
	Grant string
	Owner domain.CredentialOwner
	Team  string
	// Project is the one of the new repository.
	Project string
	// Operation is what reserves the grant, and Import whether that is an import.
	Operation string
	Import    bool
}

// check requires a pending grant of this person that nothing else has reserved.
func (p Pending) check(g *domain.ForgeGrant, now time.Time) *delegation.Error {
	if g.State != domain.GrantPending || g.Overdue(now) || g.Owner != p.Owner || g.TeamID != p.Team || g.ProjectID != "" && g.ProjectID != p.Project {
		return notUsable()
	}
	if g.Operation != "" && g.Operation != p.Operation {
		return refuse(codeInProgress, "Another operation is using this access to create a repository.")
	}
	return nil
}

func (s *Service) pending(ctx context.Context, p Pending) (*domain.ForgeGrant, *delegation.Error) {
	if s == nil {
		return nil, notHere()
	}
	g, err := s.cfg.Store.LockForgeGrant(ctx, p.Grant)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, notUsable()
	}
	if err != nil {
		return nil, failed(ctx, "read a grant", err)
	}
	if g.Overdue(s.cfg.Now()) && g.Owner == p.Owner {
		if _, err := s.endIf(ctx, g.ID, domain.GrantInvalidated, reasonExpired, func(g *domain.ForgeGrant) bool { return g.Overdue(s.cfg.Now()) }, nil); err != nil {
			return nil, failed(ctx, "end a grant", err)
		}
		return nil, notUsable()
	}
	if refused := p.check(g, s.cfg.Now()); refused != nil {
		return nil, refused
	}
	return g, s.standing(ctx, g)
}

// ForNew requires a pending grant that may create exactly the repository upstream,
// which is OWNER/REPO or its address. It changes nothing.
func (s *Service) ForNew(ctx context.Context, p Pending, upstream string) (*domain.ForgeGrant, *delegation.Error) {
	g, refused := s.pending(ctx, p)
	if refused != nil {
		return nil, refused
	}
	if strings.Contains(upstream, "://") {
		t, ok := s.ParseURL(upstream)
		if !ok || t.Provider != g.Provider {
			return nil, notUsable()
		}
		upstream = t.Name()
	}
	if !g.New || !g.Allows(domain.GrantCreateRepository) || !strings.EqualFold(g.Name, upstream) {
		return nil, notUsable()
	}
	return g, nil
}

// look asks the forge about the repository of a grant that isn't bound yet.
func (s *Service) look(ctx context.Context, g *domain.ForgeGrant, p Pending) (*Access, *delegation.Error) {
	var seen *Access
	err := s.with(ctx, g, credentials.Request{Action: string(g.Actions[0]), Look: true, Check: s.recheck(ctx, g.ID, func(now *domain.ForgeGrant) *delegation.Error {
		return p.check(now, s.cfg.Now())
	})}, func(_ context.Context, a *Access) error {
		seen = a
		return nil
	})
	return seen, refusal(ctx, "ask a forge", err)
}

// ForSource requires a pending grant for the repository at sourceURL, which exists.
// It asks the forge, and changes nothing.
func (s *Service) ForSource(ctx context.Context, p Pending, sourceURL string) (*domain.ForgeGrant, *delegation.Error) {
	g, refused := s.pending(ctx, p)
	if refused != nil {
		return nil, refused
	}
	t, ok := s.ParseURL(sourceURL)
	if !ok || g.New || t.Provider != g.Provider {
		return nil, notUsable()
	}
	a, refused := s.look(ctx, g, p)
	if refused != nil {
		return nil, refused
	}
	if !strings.EqualFold(name(a.Base().Ref), t.Name()) {
		return nil, notUsable()
	}
	return g, nil
}

// Usable requires a pending grant of this person, without asking the forge.
func (s *Service) Usable(ctx context.Context, p Pending) *delegation.Error {
	_, refused := s.pending(ctx, p)
	return refused
}

// Claim makes the token of a pending grant last beyond its pending time. The caller
// reserves the grant next. If it doesn't, the grant still ends in time.
func (s *Service) Claim(ctx context.Context, g *domain.ForgeGrant) *delegation.Error {
	_, err := s.cfg.Credentials.Claim(ctx, g.Credential, g.Owner, operation(g), nil)
	return refusal(ctx, "claim a credential", err)
}

// Reserve keeps a pending grant for p.Operation in tx, so that it doesn't expire.
func (s *Service) Reserve(ctx context.Context, tx domain.Store, p Pending) error {
	g, err := lockPending(ctx, tx, p, s.cfg.Now())
	if err != nil {
		return err
	}
	g.Operation, g.Import = p.Operation, p.Import
	return tx.SaveForgeGrant(ctx, g)
}

func lockPending(ctx context.Context, tx domain.Store, p Pending, now time.Time) (*domain.ForgeGrant, error) {
	g, err := tx.LockForgeGrant(ctx, p.Grant)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, notUsable()
	}
	if err != nil {
		return nil, err
	}
	if refused := p.check(g, now); refused != nil {
		return nil, refused
	}
	return g, nil
}

// Release gives the reservation back in tx. If the time of the grant is over, Run
// ends it then.
func (s *Service) Release(ctx context.Context, tx domain.Store, id, operation string) error {
	if s == nil || id == "" {
		return nil
	}
	g, err := tx.LockForgeGrant(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil || g.State != domain.GrantPending || g.Operation != operation {
		return err
	}
	g.Operation, g.Import = "", false
	return tx.SaveForgeGrant(ctx, g)
}

// Bind makes the grant active for the repository repoID, in tx, which creates that
// repository.
func (s *Service) Bind(ctx context.Context, tx domain.Store, p Pending, repoID int64) (*domain.ForgeGrant, error) {
	if s == nil {
		return nil, notHere()
	}
	g, err := lockPending(ctx, tx, p, s.cfg.Now())
	if err != nil {
		return nil, err
	}
	if g.Operation != p.Operation || g.ForgeRepoID == "" {
		return nil, notUsable()
	}
	g.State, g.ProjectID, g.RepoID, g.Operation, g.Import = domain.GrantActive, p.Project, repoID, "", false
	g.Revision++
	return g, tx.SaveForgeGrant(ctx, g)
}

// Track makes a new repository in Combine follow the one of g, if g allows that. With
// a fork it always follows the upstream, and gets the events of its pull requests.
func (s *Service) Track(repo *domain.Repo, g *domain.ForgeGrant) {
	if g.Fork() {
		repo.UpstreamURL, repo.UpstreamByGrant, repo.UpstreamEvents = s.URL(g.Provider, g.UpstreamName), true, true
		return
	}
	if !g.Allows(domain.GrantSync) {
		return
	}
	repo.UpstreamURL, repo.UpstreamByGrant = s.URL(g.Provider, g.Name), true
}

// only lets one call at a time create the repository of a grant.
func (s *Service) only(id string) func() {
	s.mu.Lock()
	l := s.creating[id]
	if l == nil {
		l = &sync.Mutex{}
		s.creating[id] = l
	}
	s.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// CreateRepository creates the repository of a new grant on the forge, reserved for
// p.Operation. It asks the forge at most once: if the answer is lost, it looks for
// the repository, and a repeated call goes on looking. The code is OUTCOME_UNKNOWN
// as long as that isn't clear; then the caller must keep its key. After any other
// refusal it releases the grant.
func (s *Service) CreateRepository(ctx context.Context, p Pending, description string) (*domain.ForgeGrant, *delegation.Error) {
	defer s.only(p.Grant)()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
	defer cancel()
	g, refused := s.pending(ctx, p)
	if refused != nil {
		return nil, refused
	}
	if refused := s.Claim(ctx, g); refused != nil {
		return nil, refused
	}
	if err := s.cfg.Store.Transaction(ctx, func(tx domain.Store) error { return s.Reserve(ctx, tx, p) }); err != nil {
		return nil, refusal(ctx, "reserve a grant", err)
	}
	if g.ForgeRepoID != "" { // created by an earlier try
		_, refused := s.look(ctx, g, p)
		return g, refused
	}
	err := s.use(ctx, g, credentials.Request{Action: string(domain.GrantCreateRepository), Check: s.recheck(ctx, g.ID, func(now *domain.ForgeGrant) *delegation.Error {
		if !now.Allows(domain.GrantCreateRepository) {
			return notUsable()
		}
		return p.check(now, s.cfg.Now())
	})}, func(ctx context.Context, a *Access) error { return s.create(ctx, a.Forge, g, description) })
	if err != nil {
		refused := refusal(ctx, "create a repository on a forge", err)
		if refused.Code != codeUnknown && s.sent(ctx, g) {
			// Whatever went wrong, the forge may have it.
			refused = s.unknown(ctx, g, p.Operation)
		}
		if refused.Code == codeUnknown {
			refused.OperationID = p.Operation
		}
		return nil, refused
	}
	return g, nil
}

// sent reports whether the forge was asked to create the repository, without a
// clear answer. If that can't be read, it counts as asked.
func (s *Service) sent(ctx context.Context, g *domain.ForgeGrant) bool {
	now, err := s.cfg.Store.LockForgeGrant(context.WithoutCancel(ctx), g.ID)
	return err != nil || !now.CreateAt.IsZero() && now.ForgeRepoID == "" && now.Live()
}

func (s *Service) unknown(ctx context.Context, g *domain.ForgeGrant, operation string) *delegation.Error {
	log.FromContext(ctx).Warn("it is not known whether a forge created a repository", "grant", g.ID, "repo", g.Name, "operation", operation)
	return refuse(codeUnknown, "It is not known whether "+g.Name+" was created on the forge. Repeat the call with the same key: Combine looks for it and never creates a second one.")
}

func (s *Service) create(ctx context.Context, forge domain.Forge, g *domain.ForgeGrant, description string) error {
	t, ok := s.target(g.Provider, g.Name)
	if !ok {
		return notUsable()
	}
	id := ""
	if g.CreateAt.IsZero() {
		_, err := forge.GetRepo(ctx, t.Ref)
		if err == nil {
			return refuse(codeNameTaken, "The forge has a repository with this name already.")
		}
		if !errors.Is(err, domain.ErrForgeRepoNotFound) {
			return forgeError(ctx, err)
		}
		// Saved before the forge is asked, so that nothing asks it twice.
		if err := s.note(ctx, g, func(g *domain.ForgeGrant) { g.CreateAt = s.cfg.Now() }); err != nil {
			return err
		}
		created, err := forge.CreateRepo(ctx, domain.ForgeCreateRepoRequest{
			Ref: t.Ref, Private: g.Visibility != domain.ForgePublic, Visibility: g.Visibility, Description: description,
			OwnAccount: strings.EqualFold(t.Ref.Owner, g.AccountLogin),
		})
		if err != nil {
			if refused := refusedCreate(err); refused != nil {
				if err := s.note(ctx, g, func(g *domain.ForgeGrant) { g.CreateAt = time.Time{} }); err != nil {
					return err
				}
				return refused
			}
			log.FromContext(ctx).Warn("the answer of a forge to a new repository was lost", "grant", g.ID, "repo", g.Name, "err", err)
		} else {
			id = created.ID
		}
	}

	var repo *domain.ForgeRepoInfo
	var err error
	if id != "" {
		repo, err = forge.GetRepoByID(ctx, t.Ref.Host, id)
	} else {
		repo, err = forge.GetRepo(ctx, t.Ref)
	}
	switch {
	case err != nil && id != "":
		// It is there, whatever this is. The forge is asked again before it is bound.
		repo = &domain.ForgeRepoInfo{ID: id, Ref: t.Ref, Visibility: g.Visibility}
	case errors.Is(err, domain.ErrForgeRepoNotFound) && s.cfg.Now().After(g.CreateAt.Add(createLost)):
		return &goneError{reasonUnknown}
	case err != nil:
		return s.unknown(ctx, g, g.Operation)
	case id == "" && (repo.Visibility != g.Visibility || repo.CreatedAt.Before(g.CreateAt.Add(-clockSkew)) || !repo.CanPush):
		return refuse(codeNameTaken, "The forge has a repository with this name already.")
	}
	if err := s.note(ctx, g, func(g *domain.ForgeGrant) { g.ForgeRepoID, g.Name = repo.ID, name(repo.Ref) }); err != nil {
		return err
	}
	if repo.Visibility != g.Visibility {
		return &goneError{reasonVisibility}
	}
	return nil
}

// note saves a step of creating a repository, in the store and in g.
func (s *Service) note(ctx context.Context, g *domain.ForgeGrant, change func(*domain.ForgeGrant)) error {
	now, err := s.change(context.WithoutCancel(ctx), g.ID, func(_ domain.Store, now *domain.ForgeGrant) error {
		change(now)
		return nil
	})
	if err == nil {
		*g = *now
	}
	return err
}

// refusedCreate returns the refusal if the forge certainly created nothing.
func refusedCreate(err error) error {
	var denied *domain.ForgeRefusedError
	var permission *domain.ForgePermissionError
	var limited *domain.ForgeRateLimitError
	switch {
	case errors.Is(err, domain.ErrForgeRepoExists):
		return refuse(codeNameTaken, "The forge has a repository with this name already.")
	case errors.As(err, &denied) && denied.Reason == domain.ForgeRefusedToken:
		return &goneError{reasonToken}
	case errors.As(err, &permission), errors.As(err, &denied), errors.Is(err, domain.ErrForgeRepoNotFound), errors.Is(err, domain.ErrForgeAccessDenied):
		return consent("The forge doesn't let the account of this token create the repository.")
	case errors.Is(err, domain.ErrUnsupported):
		return refuse(codeUnavailable, "The forge can't create a repository like this.")
	case errors.As(err, &limited):
		return refuse(codeUnavailable, "The forge takes no more requests with this token now. Try again later.")
	}
	return nil
}

// Preview returns a grant as it is now, whether its account could publish, and why
// it can't be used for a new repository. source is what would be imported, or empty.
func (s *Service) Preview(ctx context.Context, p Pending, source string) (*domain.ForgeGrant, bool, *delegation.Error) {
	if s == nil {
		return nil, false, notHere()
	}
	g, err := s.cfg.Store.LockForgeGrant(ctx, p.Grant)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, false, failed(ctx, "read a grant", err)
	}
	if err != nil || g.Owner != p.Owner || g.TeamID != p.Team {
		return nil, false, notUsable()
	}
	usable, refused := s.pending(ctx, p)
	if refused != nil {
		if now, err := s.cfg.Store.LockForgeGrant(ctx, p.Grant); err == nil {
			g = now
		}
		return g, false, refused
	}
	g = usable
	if g.New {
		if source != "" {
			return g, false, consent("This access is for a new repository, not for the source.")
		}
		return g, g.Allows(domain.GrantPushBranch), nil
	}
	if source == "" {
		return g, false, consent("This access is for a repository that exists, so it can't create one.")
	}
	a, refused := s.look(ctx, g, p)
	if refused == nil {
		if t, ok := s.ParseURL(source); !ok || !strings.EqualFold(t.Name(), name(a.Base().Ref)) {
			refused = consent("This access is for another repository than the source.")
		}
	}
	if now, err := s.cfg.Store.LockForgeGrant(ctx, p.Grant); err == nil {
		g = now
	}
	return g, refused == nil && a.Repo.CanPush, refused
}

// RepoGone ends the grants of a repository in Combine that was removed.
func (s *Service) RepoGone(ctx context.Context, repoID int64) {
	if s == nil {
		return
	}
	list, err := s.cfg.Store.ListRepoForgeGrants(ctx, repoID)
	for _, g := range list {
		_, eerr := s.end(ctx, g.ID, domain.GrantInvalidated, reasonNoRepo, nil)
		err = errors.Join(err, eerr)
	}
	if err != nil {
		log.FromContext(ctx).Warn("cannot end the grants of a removed repository; it is tried again", "repo_id", repoID, "err", err)
	}
}
