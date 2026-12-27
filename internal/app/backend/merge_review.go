package backend

import (
	"context"
	"errors"
	"slices"

	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
)

// leadApproves reports whether a merge into target needs a review and passed checks,
// because the merge policy leaves the main branch to the Leads. upstreamDefault is the
// default branch of the upstream if the merge happens there.
func (d *Backend) leadApproves(ctx context.Context, name, target, upstreamDefault string) (*domain.Repo, bool, error) {
	repo, err := d.store.GetRepoByName(ctx, domain.SanitizeRepo(name))
	if err != nil {
		return nil, false, err
	}
	return repo, repo.MergeCeiling == domain.MergeCeilingLead && (target == upstreamDefault || d.isMainBranch(repo, target)), nil
}

// CheckReviewedMerge returns a MergeCeilingError if the merge policy needs a review of
// the commit that a pull request here would merge, or passed checks, and it has none.
// It returns the commit that the merge must be pinned to: head, or the one that was
// reviewed if head is empty.
func (d *Backend) CheckReviewedMerge(ctx context.Context, name string, pr *domain.PullRequest, head string) (string, error) {
	repo, needed, err := d.leadApproves(ctx, name, pr.TargetBranch, "")
	if err != nil || !needed {
		return head, err
	}
	if head == "" {
		r, err := d.OpenRepo(repo.Name)
		if err != nil {
			return "", err
		}
		if head, err = r.ResolveCommit(ctx, "refs/heads/"+pr.SourceBranch); err != nil {
			return "", err
		}
	}
	verdicts, err := d.localVerdicts(ctx, pr)
	if err != nil {
		return "", err
	}
	if err := domain.CheckReviewed(verdicts, pr.AuthorID, head); err != nil {
		return "", err
	}
	return head, d.checkUpstreamChecks(ctx, repo, pr.TargetBranch, head)
}

// localVerdicts returns the reviews in Combine that approve or ask for changes.
func (d *Backend) localVerdicts(ctx context.Context, pr *domain.PullRequest) ([]domain.ReviewVerdict, error) {
	reviews, err := d.store.ListReviewsByPRID(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	var out []domain.ReviewVerdict
	for _, r := range reviews {
		if r.State == domain.ReviewStateApproved || r.State == domain.ReviewStateChangesRequested {
			out = append(out, domain.ReviewVerdict{By: r.AuthorID, Approved: r.State == domain.ReviewStateApproved, HeadSHA: r.HeadSHA})
		}
	}
	return out, nil
}

// upstreamVerdicts returns the reviews of a pull request on the forge by people who may
// write there, and those of the pull requests here between the same branches.
func (d *Backend) upstreamVerdicts(ctx context.Context, prs domain.ForgePRs, repo *domain.Repo, ref domain.ForgeRepoRef, pr *domain.ForgePR) ([]domain.ReviewVerdict, error) {
	reviews, err := prs.ListPullRequestReviews(ctx, ref, pr.Number)
	if err != nil {
		return nil, err
	}
	var out []domain.ReviewVerdict
	for _, r := range reviews {
		approved := r.State == domain.ForgePRReviewApproved
		if r.Trusted && (approved || r.State == domain.ForgePRReviewChangesRequested) {
			out = append(out, domain.ReviewVerdict{By: r.Author, Approved: approved, HeadSHA: r.HeadSHA})
		}
	}
	if !sameRepoPR(pr, ref) {
		return out, nil
	}
	local, err := d.store.ListPullRequests(ctx, repo.ID, domain.PullRequestListOptions{})
	if err != nil {
		return nil, err
	}
	for _, lp := range local {
		if lp.SourceBranch != pr.SourceBranch || lp.TargetBranch != pr.TargetBranch {
			continue
		}
		verdicts, err := d.localVerdicts(ctx, lp)
		if err != nil {
			return nil, err
		}
		for _, v := range verdicts {
			if v.Approved && v.By == lp.AuthorID {
				continue
			}
			// IDs here and names there are different things.
			v.By = "combine:" + v.By
			out = append(out, v)
		}
	}
	return out, nil
}

// checkUpstreamChecks is checkForgeChecks for a commit that is merged here. Only a
// repository with an upstream on a forge has checks.
func (d *Backend) checkUpstreamChecks(ctx context.Context, repo *domain.Repo, target, head string) error {
	if repo.UpstreamURL == "" {
		return nil
	}
	var err error
	if repo.UpstreamByGrant {
		err = d.grants.Sync(ctx, repo.ID, func(ctx context.Context, a *grants.Access) error {
			return checkForgeChecks(ctx, a.Forge, a.Repo.Ref, target, a.Repo.DefaultBranch, head)
		})
	} else {
		ref, ok := domain.ForgeRepoFromURL(repo.UpstreamURL)
		if !ok {
			return nil // a plain Git server has none
		}
		f, ferr := d.forge(ref)
		if ferr != nil {
			return d.checksUnreadable(repo.Name, ferr)
		}
		err = checkForgeChecks(ctx, f, ref, target, d.forgeDefaultBranch(ctx, ref), head)
	}
	if err != nil && !errors.Is(err, domain.ErrMergeCeiling) {
		return d.checksUnreadable(repo.Name, err)
	}
	return err
}

// checksUnreadable refuses a merge because nobody can tell whether the checks passed.
func (d *Backend) checksUnreadable(repo string, err error) error {
	d.logger.Warn("cannot read the checks of a commit that is to be merged", "repo", repo, "err", err)
	return &domain.MergeCeilingError{Reason: "Combine can't read the checks of this commit now, and the merge needs them. Try again.", Cause: domain.ErrChecksNeeded}
}

// checkForgeChecks returns a MergeCeilingError unless the checks that a forge wants
// for a branch have passed for the commit head, see domain.CheckChecks.
func checkForgeChecks(ctx context.Context, f domain.Forge, ref domain.ForgeRepoRef, target, defaultBranch, head string) error {
	known := true
	rules, err := f.ListBranchRules(ctx, ref)
	switch {
	case errors.Is(err, domain.ErrForgeAccessDenied), errors.Is(err, domain.ErrUnsupported):
		known = false
	case err != nil:
		return err
	}
	// A rule that the adapter could not read in full may want checks too.
	if slices.ContainsFunc(rules, func(r domain.ForgeBranchRule) bool { return slices.Contains(r.Unknown, "required_status_checks") }) {
		known = false
	}
	if !known {
		return domain.CheckChecks(nil, nil, false)
	}
	required := domain.RequiredChecks(rules, target, defaultBranch)
	ci, ok := f.(domain.ForgeCI)
	if !ok {
		return domain.CheckChecks(nil, required, true)
	}
	checks, err := ci.ListChecks(ctx, ref, head)
	if err != nil && !errors.Is(err, domain.ErrForgeNotFound) && !errors.Is(err, domain.ErrUnsupported) {
		return err
	}
	return domain.CheckChecks(checks, required, true)
}
