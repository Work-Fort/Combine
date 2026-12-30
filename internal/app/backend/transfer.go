package backend

import (
	"context"
	"errors"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ApprovedTransferBase reports whether commits from another Fort may build on a branch: only
// on a main branch of the repository, once it has a default branch.
func (d *Backend) ApprovedTransferBase(_ context.Context, repo *domain.Repo, branch string) (bool, error) {
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		return false, err
	}
	def := r.DefaultBranch()
	if def == "" {
		return false, nil
	}
	if _, err := r.RefID("refs/heads/" + def); errors.Is(err, domain.ErrReferenceNotExist) {
		return false, nil // every branch would count as a main branch
	} else if err != nil {
		return false, err
	}
	return d.isMainBranch(repo, branch), nil
}

// ProtectedBranch reports whether commits from another Fort may never go to a branch: the
// main branches of the repository, those that sync with an upstream, those that the desired
// forge settings protect, and all branches of a mirror.
func (d *Backend) ProtectedBranch(ctx context.Context, repo *domain.Repo, branch string) (bool, error) {
	if repo.Mirror || d.isMainBranch(repo, branch) || matchesAnyGlob(repo.UpstreamPublicBranches, branch) {
		return true, nil
	}
	rev, err := d.store.GetLatestForgeDesired(ctx, repo.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	desired, err := forgeDesiredFromRevision(repo.Name, rev)
	if err != nil {
		return false, err
	}
	if desired.Settings.Settings != nil && desired.Settings.Settings.DefaultBranch != nil && *desired.Settings.Settings.DefaultBranch == branch {
		return true, nil
	}
	for _, rule := range desired.Settings.BranchRules {
		for _, target := range rule.Targets {
			switch target {
			case domain.ForgeTargetDefaultBranch: // covered above
			case domain.ForgeTargetAllBranches:
				// Such a rule protects no branch in particular, unless it keeps
				// everything out that wasn't reviewed.
				if rule.RequirePullRequest != nil && *rule.RequirePullRequest {
					return true, nil
				}
			default:
				if matchesAnyGlob([]string{strings.TrimPrefix(target, "refs/heads/")}, branch) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
