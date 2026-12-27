package backend

import (
	"context"
	"fmt"

	gitmodule "github.com/aymanbagabas/git-module"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// IsPullRequestMergeable checks if a PR can be cleanly merged.
func (b *Backend) IsPullRequestMergeable(ctx context.Context, repoName, source, target string) (bool, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return false, fmt.Errorf("open repo: %w", err)
	}
	return r.IsMergeable(ctx, target, source)
}

// MergePullRequest performs the git merge for a PR using the specified strategy,
// if the merge ceiling of the repository lets the caller in ctx. Unless headSHA
// is empty, the source branch must be at that commit.
func (b *Backend) MergePullRequest(ctx context.Context, repoName, source, target, headSHA string, method domain.MergeMethod, message string) (*git.MergeResult, error) {
	if err := b.CheckMerge(ctx, repoName, target); err != nil {
		return nil, err
	}
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}

	switch method {
	case domain.MergeMethodMerge:
		return r.MergeBranches(ctx, target, source, headSHA, message)
	case domain.MergeMethodSquash:
		return r.SquashBranches(ctx, target, source, headSHA, message)
	case domain.MergeMethodRebase:
		return r.RebaseBranches(ctx, target, source, headSHA)
	default:
		return nil, fmt.Errorf("unsupported merge method: %s", method)
	}
}

// DiffPullRequest returns the diff between the PR's source and target branches.
func (b *Backend) DiffPullRequest(ctx context.Context, repoName, source, target string) (*git.Diff, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return r.DiffBranches(target, source)
}

// PullRequestCommits returns commits between the PR's target and source branches.
func (b *Backend) PullRequestCommits(ctx context.Context, repoName, source, target string) ([]*gitmodule.Commit, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return r.CommitsBetween(target, source)
}

// PullRequestFiles returns the list of changed files in a PR.
func (b *Backend) PullRequestFiles(ctx context.Context, repoName, source, target string) ([]git.ChangedFile, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return r.ChangedFilesBetween(target, source)
}

// PullRequestCommits are the commits a pull request's diff is between.
type PullRequestCommits struct {
	BaseSHA string
	HeadSHA string
	// MergeBaseSHA is "" when the branches share no history.
	MergeBaseSHA string
}

// ResolvePullRequestCommits returns the commits of a pull request: those
// persisted when it was merged or closed, else its branches' tips. A
// missing branch returns git.ErrRevisionNotExist.
func (b *Backend) ResolvePullRequestCommits(ctx context.Context, repoName string, pr *domain.PullRequest) (*PullRequestCommits, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	out := &PullRequestCommits{BaseSHA: pr.BaseSHA, HeadSHA: pr.HeadSHA}
	if pr.Status == domain.PullRequestStatusOpen || out.BaseSHA == "" || out.HeadSHA == "" {
		if out.BaseSHA, err = r.ResolveCommit(ctx, "refs/heads/"+pr.TargetBranch); err != nil {
			return nil, err
		}
		if out.HeadSHA, err = r.ResolveCommit(ctx, "refs/heads/"+pr.SourceBranch); err != nil {
			return nil, err
		}
	}
	if out.MergeBaseSHA, err = r.MergeBaseOf(ctx, out.BaseSHA, out.HeadSHA); err != nil {
		return nil, err
	}
	return out, nil
}

// CapturePullRequestCommits persists nothing but sets pr's BaseSHA and
// HeadSHA to its branches' tips, as far as they exist, before it is merged
// or closed.
func (b *Backend) CapturePullRequestCommits(ctx context.Context, repoName string, pr *domain.PullRequest) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return
	}
	base, berr := r.ResolveCommit(ctx, "refs/heads/"+pr.TargetBranch)
	head, herr := r.ResolveCommit(ctx, "refs/heads/"+pr.SourceBranch)
	if berr == nil && herr == nil {
		pr.BaseSHA, pr.HeadSHA = base, head
	}
}

// StructuredDiff diffs head against base within lim: against their merge
// base for a three-dot diff, else directly. A three-dot diff of commits
// without common history falls back to a direct diff.
func (b *Backend) StructuredDiff(ctx context.Context, repoName, base, head string, threeDot bool, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	r, err := b.OpenRepo(repoName)
	if err != nil {
		return nil, fmt.Errorf("open repo: %w", err)
	}
	return structuredDiff(ctx, r, base, head, threeDot, lim)
}

func structuredDiff(ctx context.Context, r *git.Repository, base, head string, threeDot bool, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	from, mb := base, ""
	if threeDot {
		var err error
		if mb, err = r.MergeBaseOf(ctx, base, head); err != nil {
			return nil, err
		}
		if mb != "" {
			from = mb
		}
	}
	d, err := r.StructuredDiff(ctx, from, head, lim)
	if err != nil {
		return nil, err
	}
	d.BaseSHA, d.HeadSHA, d.MergeBaseSHA = base, head, mb
	return d, nil
}

// PullRequestStructuredDiff returns the three-dot diff of a pull request.
func (b *Backend) PullRequestStructuredDiff(ctx context.Context, repoName string, pr *domain.PullRequest, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	c, err := b.ResolvePullRequestCommits(ctx, repoName, pr)
	if err != nil {
		return nil, err
	}
	return b.StructuredDiff(ctx, repoName, c.BaseSHA, c.HeadSHA, true, lim)
}
