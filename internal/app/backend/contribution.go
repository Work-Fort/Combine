package backend

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

// This file has what a repository does with its upstream if it contributes to that
// through a fork. A busy upstream has many events that are of no interest here, so
// only the pull requests that Combine opened are followed, one by one.

const (
	// Forges allow very few requests without a credential (GitHub 60 an hour for each
	// address), and all public upstreams share them.
	publicPollEvery = 5 * time.Minute
	publicPollPRs   = 2
	grantPollPRs    = 20
	// closedFollowed is how long a pull request that was closed may be reopened.
	closedFollowed = 7 * 24 * time.Hour
)

// ErrContribution refuses what a repository that contributes through a fork can't do.
var ErrContribution = fmt.Errorf("%w: this repository contributes to its upstream through a fork", ErrUpstreamValidation)

// contribution returns the contribution of a repository, or nil if it has none.
func (d *Backend) contribution(ctx context.Context, repo *domain.Repo) (*domain.RepoContribution, error) {
	if !repo.UpstreamByGrant {
		return nil, nil
	}
	return d.contributionOf(ctx, repo.ID)
}

// PublicForge returns the forge of a provider that never sends a token.
func (d *Backend) PublicForge(provider string) (domain.Forge, error) {
	if d.cfg.Forge != nil {
		return d.cfg.Forge, nil
	}
	adapter := d.cfg.ForgeAdapters[provider]
	if adapter == nil {
		return nil, fmt.Errorf("%w: no forge adapter for %s", ErrUpstreamValidation, provider)
	}
	d.forgeState.mu.Lock()
	defer d.forgeState.mu.Unlock()
	if f := d.forgeState.public[provider]; f != nil {
		return f, nil
	}
	env := d.forgeEnv()
	env.Token = func(context.Context, domain.ForgeRepoRef, string) (string, error) { return "", nil }
	f, err := adapter.NewForge(env)
	if err != nil {
		return nil, err
	}
	if d.forgeState.public == nil {
		d.forgeState.public = make(map[string]domain.Forge)
	}
	d.forgeState.public[provider] = f
	return f, nil
}

// readUpstream calls do with the access for reading the upstream of a repository that a
// person connected.
func (d *Backend) readUpstream(ctx context.Context, repo *domain.Repo, do func(context.Context, *grants.Access) error) error {
	c, err := d.contribution(ctx, repo)
	if err != nil {
		return err
	}
	if c == nil {
		return d.grants.Sync(ctx, repo.ID, do)
	}
	return d.grants.ReadUpstream(ctx, c, do)
}

// trackedMerge is the merge upstream of a pull request that is followed.
type trackedMerge struct {
	tracked *domain.ContributionPR
	pr      domain.ForgeEventPR
}

// pollContribution polls the pull requests that repo opened upstream, and then does
// what follows from them. It returns nil if nothing was asked.
func (p *UpstreamPoller) pollContribution(ctx context.Context, repo *domain.Repo, c *domain.RepoContribution, retentionDays int) (*repoPoll, error) {
	open, err := p.store.ListContributionPRs(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	limit, public := grantPollPRs, c.UpstreamVisibility == domain.ForgePublic
	if public {
		limit = publicPollPRs
	}
	rp := &repoPoll{p: p, repo: repo, source: c.Provider, full: c.UpstreamName, upstreamID: c.UpstreamRepoID, tags: map[string][]string{}, tracked: open[:min(limit, len(open))]}
	if len(open) == 0 {
		return rp, nil
	}
	if rp.feed, err = p.store.EnsureUpstreamFeed(ctx, repo.ID); err != nil {
		return nil, err
	}
	stored, err := p.store.ListUpstreamPollStates(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if h := retentionHorizon(p.now(), retentionDays); !h.IsZero() {
		rp.horizon = h.Unix()
	}
	source := func(ctx context.Context, src pollSource, setupErr error) error {
		prev := &domain.UpstreamPollState{Source: src.name, State: "{}"}
		if i := slices.IndexFunc(stored, func(s *domain.UpstreamPollState) bool { return s.Source == src.name }); i >= 0 {
			prev = stored[i]
		}
		return rp.pollSource(ctx, src, prev, setupErr)
	}
	pulls := pollSource{"pull_requests", (*repoPoll).pollTracked}

	asked := false
	err = p.be.grants.ReadUpstream(ctx, c, func(ctx context.Context, a *grants.Access) error {
		events := p.contributions[c.Provider]
		if events == nil {
			return fmt.Errorf("%w: no forge adapter for %s", ErrUpstreamValidation, c.Provider)
		}
		// The name as it is now, which the poll before may not have known.
		ref := a.Base().Ref
		rp.full = ref.Owner + "/" + ref.Name
		var err error
		if rp.forge, err = events.Open(ctx, ref); err != nil {
			return err
		}
		asked = true
		if err := source(ctx, pulls, nil); err != nil {
			return err
		}
		return source(ctx, pollSource{"reviews", (*repoPoll).pollReviews}, nil)
	})
	if err != nil && !asked && ctx.Err() == nil {
		if serr := source(ctx, pulls, err); serr != nil {
			err = serr
		} else {
			err = nil // it is in the state of the source
		}
	}
	// What was seen counts, also if something failed after it.
	rp.settleTracked(context.WithoutCancel(ctx), c)
	if public {
		rp.notBefore = p.now().Add(publicPollEvery * time.Duration(rp.slowdown()))
	}
	return rp, err
}

// pollTracked reads each pull request of rp.tracked, if it changed.
func (rp *repoPoll) pollTracked(ctx context.Context) error {
	rp.first = false // all of them are ours, so nothing about them is history
	rp.batch.partial = true
	for _, t := range rp.tracked {
		list, err := rp.forge.GetPullRequest(ctx, t.Number, t.Validator)
		if isMissing(err) {
			rp.looked = append(rp.looked, *t)
			rp.looked[len(rp.looked)-1].Open = false
			continue
		}
		if err != nil {
			return err
		}
		next := *t
		next.CheckedAt, next.Validator = rp.p.now(), list.Validator
		if !list.NotModified && len(list.Entries) == 1 {
			pr := list.Entries[0]
			if pr.Number != t.Number || pr.BaseRepoID != rp.upstreamID {
				return errors.New("the forge answered with a pull request of another repository")
			}
			if err := rp.pull(ctx, &pr, 0); err != nil {
				return err
			}
			next.HeadSHA = pr.HeadSHA
			if pr.MergedAt != nil {
				rp.mergedTracked = append(rp.mergedTracked, trackedMerge{tracked: t, pr: pr})
				next.Open = false
			}
			// Without a validator it is read again until nobody can expect it to be
			// reopened.
			if pr.MergedAt == nil && pr.ClosedAt != nil {
				next.Validator = domain.ForgeValidator{}
				next.Open = rp.p.now().Sub(*pr.ClosedAt) < closedFollowed
			}
		}
		rp.looked = append(rp.looked, next)
	}
	rp.done(rp.p.now().Unix())
	return nil
}

// settleTracked closes the local pull requests of those that were merged, and saves
// what the poll saw. A pull request whose merge can't be applied now is read again.
func (rp *repoPoll) settleTracked(ctx context.Context, c *domain.RepoContribution) {
	if !rp.committed {
		return // its events aren't stored, so all of it is read again
	}
	failed := map[int64]bool{}
	for _, m := range rp.mergedTracked {
		if err := rp.p.be.reconcileContribution(ctx, rp.repo, c, m); err != nil {
			rp.p.logger.Error("a merge upstream is not applied to the local pull request yet", "repo", rp.repo.Name, "number", m.pr.Number, "err", err)
			failed[m.pr.Number] = true
		}
	}
	for i := range rp.looked {
		if t := &rp.looked[i]; !failed[t.Number] {
			if err := rp.p.store.SaveContributionPR(ctx, t); err != nil && !errors.Is(err, domain.ErrNotFound) {
				rp.p.logger.Error("the state of a pull request upstream can't be saved", "repo", rp.repo.Name, "number", t.Number, "err", err)
			}
		}
	}
}

// reconcileContribution marks the open local pull request merged that a pull request
// upstream was opened for. Its repository, number and head say which one that is: the
// names of branches and repositories may be others there. A squash or rebase merge
// makes commits that nothing here has, so ancestry can't tell.
func (d *Backend) reconcileContribution(ctx context.Context, repo *domain.Repo, c *domain.RepoContribution, m trackedMerge) error {
	pr := m.pr
	logger := d.logger.With("repo", repo.Name, "upstream_number", pr.Number, "head_sha", pr.HeadSHA)
	// The forge may not name the fork any more once that is deleted.
	if pr.BaseRepoID != c.UpstreamRepoID || pr.HeadRepoID != "" && pr.HeadRepoID != c.ForkRepoID || pr.HeadSHA == "" {
		logger.Warn("a merged pull request upstream is not from the fork of this repository")
		return nil
	}
	status := domain.PullRequestStatusOpen
	open, err := d.store.ListPullRequests(ctx, repo.ID, domain.PullRequestListOptions{Status: &status})
	if err != nil {
		return err
	}
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		return err
	}
	found := false
	for _, local := range open {
		if local.Status != domain.PullRequestStatusOpen || local.TargetBranch != m.tracked.BaseRef && local.TargetBranch != pr.TargetBranch {
			continue
		}
		head, err := r.ResolveCommit(ctx, "refs/heads/"+local.SourceBranch)
		if errors.Is(err, domain.ErrRevisionNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !strings.EqualFold(head, pr.HeadSHA) {
			continue
		}
		// Before the merge is synced, so the diff outlives the branches.
		base, err := r.ResolveCommit(ctx, "refs/heads/"+local.TargetBranch)
		if err != nil {
			base = ""
		}
		if !d.markPullRequestMerged(ctx, repo, local, base, head, nil, pr.MergedAt.UTC(), nil, "contribution") {
			return errors.New("the local pull request can't be saved")
		}
		found = true
	}
	if !found {
		logger.Info("no open local pull request is at the head that was merged upstream")
	}
	return nil
}

// followUpstreamName keeps the address of an upstream that got another name. The owner
// never changes here: a person must confirm another one, and then the address follows.
func (d *Backend) followUpstreamName(ctx context.Context, repo *domain.Repo, c *domain.RepoContribution, now string) {
	address := d.grants.URL(c.Provider, now)
	if now == c.UpstreamName && (address == "" || address == repo.UpstreamURL) || !domain.ValidForgeRepository(now) {
		return
	}
	err := d.store.Transaction(ctx, func(tx domain.Store) error {
		cur, err := tx.GetContribution(ctx, repo.ID)
		if err != nil {
			return err
		}
		stored, err := tx.GetRepoByID(ctx, repo.ID)
		if err != nil {
			return err
		}
		if !domain.SameForgeOwner(cur.UpstreamName, now) {
			return nil
		}
		if cur.UpstreamName != now {
			cur.UpstreamName = now
			cur.Revision++
		}
		if address != "" {
			stored.UpstreamURL = address
		}
		if err := tx.SaveContribution(ctx, cur); err != nil {
			return err
		}
		return tx.UpdateRepo(ctx, stored)
	})
	if err != nil {
		d.logger.Warn("the new name of an upstream can't be saved", "repo", repo.Name, "err", err)
		return
	}
	d.cache.Delete(repo.Name)
}
