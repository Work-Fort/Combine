package grants

import (
	"context"
	"errors"
	"slices"
	"strings"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/app/credentials"
	"github.com/Work-Fort/Combine/internal/app/delegation"
	"github.com/Work-Fort/Combine/internal/domain"
)

// This file has what is special about contributing to an upstream through a fork: a
// grant is about two repositories then. Branches go to the fork, and all the rest is
// about the upstream, which is read without a credential if it is public.

const (
	reasonNotFork            = "The forge no longer says that the repository is a fork of the upstream."
	reasonUpstreamMoved      = "The upstream has another owner on the forge now."
	reasonUpstreamVisibility = "The visibility of the upstream changed on the forge, or it is gone."
)

// confirmAgain are the reasons after which the person must give access again, because
// something isn't what they confirmed.
var confirmAgain = []string{reasonMoved, reasonVisibility, reasonNotFork, reasonUpstreamMoved, reasonUpstreamVisibility}

// Base returns the repository that pull requests go into.
func (a *Access) Base() domain.ForgeRepoInfo {
	if a.Upstream != nil {
		return *a.Upstream
	}
	return a.Repo
}

// GitBase runs a git command that reads the repository of Base.
func (a *Access) GitBase(ctx context.Context, call domain.ForgeGitCall) (string, error) {
	if a.Upstream == nil {
		return a.Git(ctx, call)
	}
	if call.Network == nil {
		call.Network = a.network
	}
	if a.Upstream.Visibility == domain.ForgePublic {
		return a.s.cfg.Git.RunPublic(ctx, a.origin, name(a.Upstream.Ref), call)
	}
	return a.s.cfg.Git.RunWithToken(ctx, a.origin, name(a.Upstream.Ref), a.token, call)
}

// reader returns the forge and the context to read an upstream with. A public one is
// read like by somebody who isn't signed in.
func (s *Service) reader(ctx context.Context, provider string, v domain.ForgeVisibility, forge domain.Forge) (context.Context, domain.Forge, error) {
	if v != domain.ForgePublic {
		return ctx, forge, nil
	}
	if s.cfg.Public == nil {
		return nil, nil, domain.Unsupported(provider, "reading a public repository without a credential")
	}
	public, err := s.cfg.Public(provider)
	return domain.WithForgeToken(ctx, domain.ForgeToken{}), public, err
}

// lookUpstream returns the upstream of g as the forge shows it now, if it still is what
// the person confirmed. fork is the other repository, as the forge just showed it.
func (s *Service) lookUpstream(ctx context.Context, forge domain.Forge, g *domain.ForgeGrant, fork *domain.ForgeRepoInfo) (*domain.ForgeRepoInfo, error) {
	if !slices.Contains(fork.ForkOf, g.UpstreamRepoID) {
		return nil, &goneError{reasonNotFork}
	}
	rctx, forge, err := s.reader(ctx, g.Provider, g.UpstreamVisibility, forge)
	if err != nil {
		return nil, err
	}
	up, err := forge.GetRepoByID(rctx, s.host(g), g.UpstreamRepoID)
	if err != nil {
		err = forgeError(ctx, err)
		var gone *goneError
		if errors.As(err, &gone) && gone.reason == reasonNoAccess {
			return nil, &goneError{reasonUpstreamVisibility}
		}
		return nil, err
	}
	if reason := upstreamChanged(up, g.UpstreamRepoID, g.UpstreamName, g.UpstreamVisibility); reason != "" {
		return nil, &goneError{reason}
	}
	return up, nil
}

// upstreamChanged returns why up is not the upstream that the person confirmed, or "".
// Another name with the same owner is fine.
func upstreamChanged(up *domain.ForgeRepoInfo, id, fullName string, v domain.ForgeVisibility) string {
	switch {
	case up.ID != id, up.Visibility != v:
		return reasonUpstreamVisibility
	case !domain.SameForgeOwner(name(up.Ref), fullName):
		return reasonUpstreamMoved
	}
	return ""
}

// verifyFork asks the forge for the upstream of a new grant, whose fork was read
// already. The forge itself must say that the one is a fork of the other.
func (s *Service) verifyFork(ctx context.Context, g *domain.ForgeGrant, upstream Target, forge domain.Forge, fork *domain.ForgeRepoInfo) *delegation.Error {
	rctx, public, err := s.reader(ctx, g.Provider, domain.ForgePublic, forge)
	if err != nil {
		return failed(ctx, "use a forge", err)
	}
	up, err := public.GetRepo(rctx, upstream.Ref)
	var denied *domain.ForgeRefusedError
	if errors.Is(err, domain.ErrForgeRepoNotFound) || errors.Is(err, domain.ErrForgeAccessDenied) || errors.As(err, &denied) {
		// It isn't public. The person may see it.
		if up, err = forge.GetRepo(ctx, upstream.Ref); err == nil && up.Visibility == domain.ForgePublic {
			return refuse(codeUnavailable, "The forge can't be asked about the upstream without a credential now. Try again.")
		}
	}
	if err != nil {
		return given(ctx, err)
	}
	full := name(up.Ref)
	switch {
	case up.ID == "" || visibilities[up.Visibility] == 0 || !domain.ValidForgeRepository(full):
		return refuse(codeUnavailable, "The forge doesn't say enough about the upstream.")
	case up.ID == fork.ID:
		return invalid("upstream_url and fork_url name the same repository.")
	case !slices.Contains(fork.ForkOf, up.ID):
		return consent("The forge doesn't say that " + name(fork.Ref) + " is a fork of " + full + ".")
	}
	g.UpstreamRepoID, g.UpstreamName, g.UpstreamVisibility, g.DefaultBranch = up.ID, full, up.Visibility, up.DefaultBranch
	return nil
}

// Contribution returns what g connects a repository with.
func Contribution(g *domain.ForgeGrant, repoID int64, baseRef string) *domain.RepoContribution {
	return &domain.RepoContribution{
		RepoID: repoID, Provider: g.Provider, UpstreamRepoID: g.UpstreamRepoID, ForkRepoID: g.ForgeRepoID, UpstreamBaseRef: baseRef,
		UpstreamName: g.UpstreamName, ForkName: g.Name, UpstreamVisibility: g.UpstreamVisibility, ForkVisibility: g.Visibility,
		ForkVerified: true, AccountID: g.AccountID, AccountLogin: g.AccountLogin, Revision: 1,
	}
}

// ShowContribution returns the contribution as the API shows it.
func ShowContribution(c *domain.RepoContribution) *combinev1.RepoContribution {
	return &combinev1.RepoContribution{
		Provider: c.Provider, UpstreamRepoId: c.UpstreamRepoID, ForkRepoId: c.ForkRepoID, UpstreamBaseRef: c.UpstreamBaseRef,
		UpstreamName: c.UpstreamName, ForkName: c.ForkName,
		UpstreamVisibility: visibilities[c.UpstreamVisibility], ForkVisibility: visibilities[c.ForkVisibility], ForkVerified: c.ForkVerified,
		PublishingAccountId: c.AccountID, PublishingAccountLogin: c.AccountLogin, Revision: c.Revision,
	}
}

// matches requires that a grant for a repository that is here already connects it as it
// is connected, and brings the contribution up to date if save is set.
func matches(ctx context.Context, store domain.Store, g *domain.ForgeGrant, save bool) error {
	c, err := store.GetContribution(ctx, g.RepoID)
	if errors.Is(err, domain.ErrNotFound) {
		if g.Fork() {
			return invalid("The repository doesn't contribute through a fork. That is chosen when it is imported.")
		}
		return nil
	}
	switch {
	case err != nil:
		return err
	case !g.Fork():
		return invalid("The repository contributes through a fork, so the access must be for that fork and its upstream.")
	case c.Provider != g.Provider || c.UpstreamRepoID != g.UpstreamRepoID || c.ForkRepoID != g.ForgeRepoID:
		return consent("The repository contributes through another fork or to another upstream.")
	case !save:
		return nil
	}
	return refresh(ctx, store, c, g)
}

// refresh saves what the forge said about both repositories of g.
func refresh(ctx context.Context, tx domain.Store, c *domain.RepoContribution, g *domain.ForgeGrant) error {
	now := Contribution(g, c.RepoID, c.UpstreamBaseRef)
	if now.Revision = c.Revision; *now == *c {
		return nil
	}
	now.Revision++
	return tx.SaveContribution(ctx, now)
}

// unverified notes at the end of a grant that something isn't what was confirmed.
func unverified(ctx context.Context, reason string) func(domain.Store, *domain.ForgeGrant) error {
	return func(tx domain.Store, g *domain.ForgeGrant) error {
		if !g.Fork() || g.RepoID == 0 || !slices.Contains(confirmAgain, reason) {
			return nil
		}
		c, err := tx.GetContribution(ctx, g.RepoID)
		if errors.Is(err, domain.ErrNotFound) || err == nil && !c.ForkVerified {
			return nil
		}
		if err != nil {
			return err
		}
		c.ForkVerified = false
		c.Revision++
		return tx.SaveContribution(ctx, c)
	}
}

// upstreamUnverified notes that the upstream isn't what was confirmed, which a read
// without a grant found. If a person confirmed another one since c was read, that stays.
func (s *Service) upstreamUnverified(ctx context.Context, c *domain.RepoContribution) error {
	return s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		now, err := tx.GetContribution(ctx, c.RepoID)
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !now.ForkVerified || now.UpstreamVisibility != c.UpstreamVisibility || !domain.SameForgeOwner(now.UpstreamName, c.UpstreamName) {
			return nil
		}
		now.ForkVerified = false
		now.Revision++
		return tx.SaveContribution(ctx, now)
	})
}

// ForContribution requires a pending grant for exactly the fork and the upstream in
// want, that sourceURL is that upstream, and that the branch is there. It asks the
// forge, and changes nothing.
func (s *Service) ForContribution(ctx context.Context, p Pending, sourceURL string, want *combinev1.RepoContribution) (*domain.ForgeGrant, *delegation.Error) {
	g, refused := s.ForSource(ctx, p, sourceURL)
	if refused != nil {
		return nil, refused
	}
	switch {
	case !g.Fork(), want.GetProvider() != g.Provider, want.GetUpstreamRepoId() != g.UpstreamRepoID, want.GetForkRepoId() != g.ForgeRepoID:
		return nil, consent("The access is not for this fork and this upstream.")
	case want.GetUpstreamBaseRef() == "":
		return nil, invalid("contribution.upstream_base_ref is required.")
	}
	return g, s.hasBranch(ctx, g, p, want.GetUpstreamBaseRef())
}

func (s *Service) hasBranch(ctx context.Context, g *domain.ForgeGrant, p Pending, branch string) *delegation.Error {
	err := s.with(ctx, g, credentials.Request{Action: string(g.Actions[0]), Look: true, Check: s.recheck(ctx, g.ID, func(now *domain.ForgeGrant) *delegation.Error {
		return p.check(now, s.cfg.Now())
	})}, func(ctx context.Context, a *Access) error {
		ctx, forge, err := s.reader(ctx, g.Provider, a.Upstream.Visibility, a.Forge)
		if err != nil {
			return err
		}
		prs, ok := forge.(domain.ForgePRs)
		if !ok {
			return domain.Unsupported(forge.Kind(), "upstream pull requests")
		}
		_, err = prs.BranchHead(ctx, a.Upstream.Ref, branch)
		if errors.Is(err, domain.ErrForgeNotFound) {
			return invalid("The upstream has no branch " + branch + ".")
		}
		return err
	})
	return refusal(ctx, "ask a forge about a branch", err)
}

// ReadUpstream calls do with the access for reading the upstream of a contribution. A
// public one needs no grant: Access has neither one nor a token then, and Forge is
// nil. It is found by its ID, whatever its name is now. If it has another owner or is
// not public any more, nothing is read until a person gives access again.
func (s *Service) ReadUpstream(ctx context.Context, c *domain.RepoContribution, do func(context.Context, *Access) error) error {
	if s == nil {
		return domain.ErrGrantNeeded
	}
	if c.UpstreamVisibility != domain.ForgePublic {
		return s.Sync(ctx, c.RepoID, do)
	}
	ctx, forge, err := s.reader(ctx, c.Provider, domain.ForgePublic, nil)
	if err != nil {
		return err
	}
	o := s.origin(c.Provider)
	if o == nil {
		return notHere()
	}
	a := &Access{s: s, origin: o.String(), public: func(ctx context.Context) (*domain.ForgeRepoInfo, error) {
		up, err := forge.GetRepoByID(ctx, strings.ToLower(o.Host), c.UpstreamRepoID)
		reason := ""
		switch {
		case errors.Is(err, domain.ErrForgeRepoNotFound):
			reason = reasonUpstreamVisibility
		case err != nil:
			return nil, err
		default:
			reason = upstreamChanged(up, c.UpstreamRepoID, c.UpstreamName, c.UpstreamVisibility)
		}
		if reason == "" {
			return up, nil
		}
		if err := s.upstreamUnverified(ctx, c); err != nil {
			return nil, err
		}
		return nil, refuse(codeConfirmation, reason+" A person must give access again.")
	}}
	if s.cfg.Network != nil {
		if a.network, err = s.cfg.Network(ctx); err != nil {
			return err
		}
	}
	if err := a.Check(ctx); err != nil {
		return err
	}
	return do(ctx, a)
}

// renamed saves new names of the repositories of g.
func (s *Service) renamed(ctx context.Context, g *domain.ForgeGrant, a *Access) {
	upstream := g.UpstreamName
	if a.Upstream != nil {
		upstream = name(a.Upstream.Ref)
	}
	if name(a.Repo.Ref) == g.Name && upstream == g.UpstreamName {
		return
	}
	if _, err := s.change(ctx, g.ID, func(tx domain.Store, now *domain.ForgeGrant) error {
		now.Name, now.UpstreamName = name(a.Repo.Ref), upstream
		now.Revision++
		if !now.Fork() || now.RepoID == 0 {
			return nil
		}
		c, err := tx.GetContribution(ctx, now.RepoID)
		if err != nil {
			return err
		}
		return refresh(ctx, tx, c, now)
	}); err != nil {
		log.FromContext(ctx).Warn("cannot save the new name of a repository", "grant", g.ID, "err", err)
	}
}
