package backend

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// UpstreamMergedPR describes a pull request merged on the upstream forge, for
// reconciling the local pull request of the same branches.
type UpstreamMergedPR struct {
	SourceBranch string
	TargetBranch string
	// HeadSHA is the head commit the upstream pull request was merged at.
	HeadSHA string
	// Fork is true when the source branch lives in another repository.
	Fork bool
	// MergeMethod is nil when unknown.
	MergeMethod *domain.MergeMethod
	// MergedAt defaults to now.
	MergedAt time.Time
}

// ReconcileMergedPullRequestsByAncestry marks open local pull requests into
// targetBranch merged when the target branch advanced from oldOID to newOID
// and the head of their source branch newly became reachable from it. Pull
// requests whose head was reachable from oldOID already, e.g. freshly
// created branches without commits, are left open. actor may be nil.
// Failures are logged, never returned; it returns the numbers of the pull
// requests it marked merged.
func (d *Backend) ReconcileMergedPullRequestsByAncestry(ctx context.Context, repo *domain.Repo, targetBranch, oldOID, newOID string, actor *domain.Identity) []int64 {
	if repo == nil || targetBranch == "" || oldOID == "" || newOID == "" || git.IsZeroHash(oldOID) || git.IsZeroHash(newOID) || oldOID == newOID {
		return nil
	}
	logger := d.logger.With("repo", repo.Name, "target_branch", targetBranch, "old_oid", oldOID, "new_oid", newOID)
	open, err := d.openPullRequestsInto(ctx, repo, targetBranch)
	if err != nil {
		logger.Error("pull request reconciliation: listing open pull requests failed", "err", err)
		return nil
	}
	if len(open) == 0 {
		return nil
	}
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		logger.Error("pull request reconciliation: opening repository failed", "err", err)
		return nil
	}
	var merged []int64
	for _, pr := range open {
		if pr.SourceBranch == "" || pr.SourceBranch == targetBranch {
			continue
		}
		head, err := r.ResolveCommit(ctx, "refs/heads/"+pr.SourceBranch)
		if err != nil {
			if !errors.Is(err, git.ErrRevisionNotExist) {
				logger.Warn("pull request reconciliation: resolving source branch failed", "pr_number", pr.Number, "source_branch", pr.SourceBranch, "err", err)
			}
			continue
		}
		before, err := r.IsAncestor(ctx, head, oldOID)
		if err != nil {
			logger.Warn("pull request reconciliation: ancestry check failed", "pr_number", pr.Number, "err", err)
			continue
		}
		if before {
			continue
		}
		after, err := r.IsAncestor(ctx, head, newOID)
		if err != nil {
			logger.Warn("pull request reconciliation: ancestry check failed", "pr_number", pr.Number, "err", err)
			continue
		}
		if !after {
			continue
		}
		if d.markPullRequestMerged(ctx, repo, pr, oldOID, head, nil, time.Now().UTC(), actor, "ancestry") {
			merged = append(merged, pr.Number)
		}
	}
	return merged
}

// ReconcileMergedPullRequestsByUpstreamPR marks open local pull requests of
// the same source and target branches as an upstream pull request merged,
// which covers squash and rebase merges that ancestry cannot see. It only
// acts on same-repository upstream pull requests whose head is exactly where
// the local source branch is, so a branch that moved on or was reused keeps
// its pull request open. actor may be nil. Failures are logged, never
// returned; it returns the numbers of the pull requests it marked merged.
func (d *Backend) ReconcileMergedPullRequestsByUpstreamPR(ctx context.Context, repo *domain.Repo, up UpstreamMergedPR, actor *domain.Identity) []int64 {
	if repo == nil || up.Fork || up.SourceBranch == "" || up.TargetBranch == "" || up.SourceBranch == up.TargetBranch || up.HeadSHA == "" {
		return nil
	}
	logger := d.logger.With("repo", repo.Name, "source_branch", up.SourceBranch, "target_branch", up.TargetBranch, "head_sha", up.HeadSHA)
	open, err := d.openPullRequestsInto(ctx, repo, up.TargetBranch)
	if err != nil {
		logger.Error("pull request reconciliation: listing open pull requests failed", "err", err)
		return nil
	}
	var matching []*domain.PullRequest
	for _, pr := range open {
		if pr.SourceBranch == up.SourceBranch {
			matching = append(matching, pr)
		}
	}
	if len(matching) == 0 {
		return nil
	}
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		logger.Error("pull request reconciliation: opening repository failed", "err", err)
		return nil
	}
	head, err := r.ResolveCommit(ctx, "refs/heads/"+up.SourceBranch)
	if err != nil {
		logger.Info("pull request reconciliation skipped: local source branch not found", "err", err)
		return nil
	}
	if !strings.EqualFold(head, up.HeadSHA) {
		logger.Info("pull request reconciliation skipped: local source branch is not at the merged head", "local_head", head)
		return nil
	}
	// The target branch before the merge is synced, so the diff of the pull
	// request outlives its branches.
	base, err := r.ResolveCommit(ctx, "refs/heads/"+up.TargetBranch)
	if err != nil {
		base = ""
	}
	at := up.MergedAt
	if at.IsZero() {
		at = time.Now()
	}
	var merged []int64
	for _, pr := range matching {
		if d.markPullRequestMerged(ctx, repo, pr, base, head, up.MergeMethod, at.UTC(), actor, "upstream_pr") {
			merged = append(merged, pr.Number)
		}
	}
	return merged
}

func (d *Backend) openPullRequestsInto(ctx context.Context, repo *domain.Repo, targetBranch string) ([]*domain.PullRequest, error) {
	status := domain.PullRequestStatusOpen
	prs, err := d.store.ListPullRequests(ctx, repo.ID, domain.PullRequestListOptions{Status: &status})
	if err != nil {
		return nil, err
	}
	out := prs[:0]
	for _, pr := range prs {
		if pr.Status == domain.PullRequestStatusOpen && pr.TargetBranch == targetBranch {
			out = append(out, pr)
		}
	}
	return out, nil
}

// markPullRequestMerged persists pr as merged and sends the
// pull_request_merged webhook. It reports whether pr was updated.
func (d *Backend) markPullRequestMerged(ctx context.Context, repo *domain.Repo, pr *domain.PullRequest, base, head string, method *domain.MergeMethod, at time.Time, actor *domain.Identity, reason string) bool {
	pr.Status = domain.PullRequestStatusMerged
	pr.BaseSHA, pr.HeadSHA = base, head
	pr.MergedAt = &at
	pr.MergeMethod = method
	pr.MergedBy = nil
	if actor != nil && actor.ID != "" {
		id := actor.ID
		pr.MergedBy = &id
	}
	if err := d.store.UpdatePullRequest(ctx, pr); err != nil {
		d.logger.Error("pull request reconciliation: updating pull request failed", "repo", repo.Name, "pr_number", pr.Number, "err", err)
		return false
	}
	d.logger.Info("pull request reconciled as merged", "repo", repo.Name, "pr_number", pr.Number, "reason", reason,
		"source_branch", pr.SourceBranch, "target_branch", pr.TargetBranch, "base_sha", base, "head_sha", head)
	d.sendPullRequestMerged(ctx, actor, repo, pr)
	return true
}

func (d *Backend) sendPullRequestMerged(ctx context.Context, actor *domain.Identity, repo *domain.Repo, pr *domain.PullRequest) {
	// Webhooks read the store and the configuration from the context, which
	// background callers may not carry.
	if config.FromContext(ctx) == nil {
		d.logger.Debug("pull_request_merged webhook not sent: no configuration in context", "repo", repo.Name, "pr_number", pr.Number)
		return
	}
	if domain.StoreFromContext(ctx) == nil {
		ctx = domain.WithStoreContext(ctx, d.store)
	}
	wh, err := webhook.NewPullRequestMergedEvent(ctx, actor, repo, pr)
	if err != nil {
		d.logger.Error("error creating pull_request_merged webhook", "repo", repo.Name, "pr_number", pr.Number, "err", err)
		return
	}
	send := d.sendEvent
	if send == nil {
		send = webhook.SendEvent
	}
	if err := send(ctx, wh); err != nil {
		d.logger.Error("error sending pull_request_merged webhook", "repo", repo.Name, "pr_number", pr.Number, "err", err)
	}
}

// localIdentity returns the local identity of id, or nil.
func (d *Backend) localIdentity(ctx context.Context, id string) *domain.Identity {
	if id == "" {
		return nil
	}
	ident, err := d.store.GetIdentityByID(ctx, id)
	if err != nil {
		return nil
	}
	return ident
}
