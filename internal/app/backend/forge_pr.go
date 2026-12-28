package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// AutoSyncMerge is the trigger of the automatic upstream sync that follows a
// merge of an upstream pull request through Combine.
const AutoSyncMerge = "merge"

// ErrForgePRForbidden is returned when the caller may not act on a pull
// request's target branch.
var ErrForgePRForbidden = errors.New("forbidden")

// ForgePRAuthorizer reports whether the caller holds capability on a branch
// of the repository, e.g. pr:merge on the pull request's target branch.
type ForgePRAuthorizer func(capability, branch string) (bool, error)

// ForgePRActor is who acts on an upstream pull request or issue, for the audit trail
// only. OnBehalfOf never affects authorization and is never written to the
// forge.
type ForgePRActor struct {
	ActorID    string
	ActorName  string
	OnBehalfOf string
}

// ForgePRList lists pull requests of a repository's upstream.
type ForgePRList struct {
	Repo         string           `json:"repo"`
	Upstream     string           `json:"upstream"`
	State        string           `json:"state"`
	PullRequests []domain.ForgePR `json:"pull_requests"`
}

// ForgePRReviewInput submits a review on an upstream pull request.
type ForgePRReviewInput struct {
	// Event is APPROVE, COMMENT or REQUEST_CHANGES, in any case, with
	// dashes or underscores.
	Event   string
	Body    string
	HeadSHA string
}

// ForgePRMergeInput merges an upstream pull request.
type ForgePRMergeInput struct {
	// HeadSHA pins the reviewed head commit; it is required.
	HeadSHA string
	// MergeMethod defaults to the repository's first allowed method of
	// merge, squash and rebase.
	MergeMethod   domain.MergeMethod
	CommitTitle   string
	CommitMessage string
	// DeleteBranch deletes the source branch after the merge, if it is a
	// branch of the upstream repository other than its base branches.
	DeleteBranch bool
}

// ForgePRCloseInput closes an upstream pull request.
type ForgePRCloseInput struct {
	Comment string
}

// ForgePRUpdateInput changes an upstream pull request. Nil fields stay as they
// are.
type ForgePRUpdateInput struct {
	// Base is the new target branch, by its name on the upstream.
	Base  *string
	Title *string
	// Body is the new description; empty clears it.
	Body *string
}

// ForgePRMergeOutput is the outcome of a merge. AlreadyMerged is true when
// the pull request was merged before at the same head commit.
type ForgePRMergeOutput struct {
	SHA                 string             `json:"sha"`
	Merged              bool               `json:"merged"`
	AlreadyMerged       bool               `json:"already_merged"`
	Message             string             `json:"message"`
	Repo                string             `json:"repo"`
	Upstream            string             `json:"upstream"`
	Number              int                `json:"number"`
	MergeMethod         domain.MergeMethod `json:"merge_method,omitempty"`
	TargetBranch        string             `json:"target_branch"`
	BaseSynced          bool               `json:"base_synced"`
	BranchDeleted       bool               `json:"branch_deleted"`
	BranchDeleteWarning string             `json:"branch_delete_warning,omitempty"`
	// LocalPullRequestsMerged are the numbers of the local pull requests of
	// the same branches that were marked merged with it.
	LocalPullRequestsMerged []int64 `json:"local_pull_requests_merged,omitempty"`
	// LocalBranchDeleted is true when delete_branch also deleted the local
	// source branch.
	LocalBranchDeleted bool `json:"local_branch_deleted"`
}

// forgePRs returns the pull request part of the forge adapter.
func (d *Backend) forgePRs(ref domain.ForgeRepoRef) (domain.ForgePRs, error) {
	f, err := d.forge(ref)
	if err != nil {
		return nil, err
	}
	prs, ok := f.(domain.ForgePRs)
	if !ok {
		return nil, domain.Unsupported(f.Kind(), "upstream pull requests")
	}
	return prs, nil
}

func invalidPR(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidForgePRRequest, fmt.Sprintf(format, args...))
}

func checkPRNumber(number int) error {
	if number <= 0 {
		return invalidPR("invalid pull request number %d", number)
	}
	return nil
}

// forgePRContext resolves a repository's upstream and its pull request port.
func (d *Backend) forgePRContext(ctx context.Context, name string) (*domain.Repo, domain.ForgeRepoRef, domain.ForgePRs, error) {
	repo, ref, err := d.forgeRepo(ctx, name)
	if err != nil {
		return nil, ref, nil, err
	}
	prs, err := d.forgePRs(ref)
	if err != nil {
		return nil, ref, nil, err
	}
	return repo, ref, prs, nil
}

// ForgePullRequest returns a pull request of a repository's upstream.
func (d *Backend) ForgePullRequest(ctx context.Context, name string, number int) (*domain.ForgePR, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	_, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	return prs.GetPullRequest(ctx, ref, number)
}

// ForgePullRequests lists the pull requests of a repository's upstream in a
// state: open (default), closed or all.
func (d *Backend) ForgePullRequests(ctx context.Context, name, state string) (*ForgePRList, error) {
	state = strings.ToLower(strings.TrimSpace(state))
	if state == "" {
		state = domain.ForgePRStateOpen
	}
	switch state {
	case domain.ForgePRStateOpen, domain.ForgePRStateClosed, domain.ForgePRStateAll:
	default:
		return nil, invalidPR("state must be open, closed or all, not %q", state)
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	list, err := prs.ListPullRequests(ctx, ref, domain.ForgePRListOptions{State: state})
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []domain.ForgePR{}
	}
	return &ForgePRList{Repo: repo.Name, Upstream: ref.String(), State: state, PullRequests: list}, nil
}

// fetchAuthorizedPR reads a pull request and checks that the caller holds
// capability on its target branch.
func fetchAuthorizedPR(ctx context.Context, prs domain.ForgePRs, ref domain.ForgeRepoRef, number int, capability string, authorize ForgePRAuthorizer) (*domain.ForgePR, error) {
	pr, err := prs.GetPullRequest(ctx, ref, number)
	if err != nil {
		return nil, err
	}
	if err := requireOnBranch(authorize, capability, pr.TargetBranch); err != nil {
		return nil, err
	}
	return pr, nil
}

// requireOnBranch returns ErrForgePRForbidden unless the caller holds
// capability on branch.
func requireOnBranch(authorize ForgePRAuthorizer, capability, branch string) error {
	allowed := false
	if authorize != nil {
		var err error
		if allowed, err = authorize(capability, branch); err != nil {
			return err
		}
	}
	if !allowed {
		return fmt.Errorf("%w: %s on branch %q is required", ErrForgePRForbidden, capability, branch)
	}
	return nil
}

func (d *Backend) prAudit(action string, repo *domain.Repo, ref domain.ForgeRepoRef, number int, actor ForgePRActor) []any {
	attrs := []any{
		"audit", "forge_pr_" + action, "action", action, "actor_id", actor.ActorID, "actor_name", actor.ActorName,
		"repo", repo.Name, "upstream", ref.String(), "pr_number", number,
	}
	if actor.OnBehalfOf != "" {
		attrs = append(attrs, "on_behalf_of", actor.OnBehalfOf)
	}
	return attrs
}

// ReviewForgePullRequest submits a review on a pull request of a
// repository's upstream. The caller needs pr:write on its target branch.
func (d *Backend) ReviewForgePullRequest(ctx context.Context, name string, number int, in ForgePRReviewInput, actor ForgePRActor, authorize ForgePRAuthorizer) (*domain.ForgePRReviewResult, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	event := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(in.Event), "-", "_"))
	switch event {
	case domain.ForgePRReviewApprove:
	case domain.ForgePRReviewComment, domain.ForgePRReviewRequestChanges:
		if strings.TrimSpace(in.Body) == "" {
			return nil, invalidPR("a %s review needs a body", event)
		}
	default:
		return nil, invalidPR("event must be APPROVE, COMMENT or REQUEST_CHANGES, not %q", in.Event)
	}
	if in.HeadSHA != "" && !commitSHA.MatchString(in.HeadSHA) {
		return nil, invalidPR("%q is not a commit sha", in.HeadSHA)
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	pr, err := fetchAuthorizedPR(ctx, prs, ref, number, "pr:write", authorize)
	if err != nil {
		return nil, err
	}
	if in.HeadSHA != "" && !sameSHA(pr.HeadSHA, in.HeadSHA) {
		return nil, &domain.ForgePRHeadMismatchError{Expected: in.HeadSHA, Actual: pr.HeadSHA}
	}
	res, err := prs.ReviewPullRequest(ctx, ref, number, domain.ForgePRReviewRequest{Event: event, Body: in.Body, HeadSHA: in.HeadSHA})
	logger := d.logger.With(d.prAudit("review", repo, ref, number, actor)...).With("event", event, "target_branch", pr.TargetBranch, "head_sha", pr.HeadSHA)
	if err != nil {
		logger.Warn("forge refused pull request review", "err", err)
		return nil, err
	}
	logger.Info("forge pr review", "review_id", res.ID)
	return res, nil
}

// UpdateForgePullRequest changes the target branch, title or body of a pull
// request of a repository's upstream. The caller needs pr:write on its target
// branch and, to change that, on the new one too, so rights on some branches
// can't be used to move pull requests from or to others.
func (d *Backend) UpdateForgePullRequest(ctx context.Context, name string, number int, in ForgePRUpdateInput, actor ForgePRActor, authorize ForgePRAuthorizer) (*domain.ForgePR, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	upd := domain.ForgePRUpdate{Base: in.Base, Title: in.Title, Body: in.Body}
	if err := upd.Validate(); err != nil {
		return nil, err
	}
	if in.Base != nil {
		// The checked branch must be the one the forge gets: no refs/heads/.
		base := strings.TrimSpace(*in.Base)
		if err := ValidateBranchName(base); err != nil {
			return nil, err
		}
		upd.Base = &base
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	pr, err := fetchAuthorizedPR(ctx, prs, ref, number, "pr:write", authorize)
	if err != nil {
		return nil, err
	}
	logger := d.logger.With(d.prAudit("update", repo, ref, number, actor)...).With(
		"target_branch", pr.TargetBranch, "head_sha", pr.HeadSHA, "title_changed", upd.Title != nil, "body_changed", upd.Body != nil)
	if upd.Base != nil {
		if err := requireOnBranch(authorize, "pr:write", *upd.Base); err != nil {
			return nil, err
		}
		logger = logger.With("new_target_branch", *upd.Base)
	}
	updated, err := prs.UpdatePullRequest(ctx, ref, number, upd)
	if err != nil {
		logger.Warn("forge refused pull request update", "err", err)
		return nil, err
	}
	logger.Info("forge pr update")
	return updated, nil
}

// CloseForgePullRequest closes a pull request of a repository's upstream
// without merging it, posting comment first if set. The caller needs pr:write
// on its target branch. Merged pull requests cannot be closed; closed ones
// are returned as they are unless there is a comment to post.
func (d *Backend) CloseForgePullRequest(ctx context.Context, name string, number int, in ForgePRCloseInput, actor ForgePRActor, authorize ForgePRAuthorizer) (*domain.ForgePR, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	pr, err := fetchAuthorizedPR(ctx, prs, ref, number, "pr:write", authorize)
	if err != nil {
		return nil, err
	}
	logger := d.logger.With(d.prAudit("close", repo, ref, number, actor)...).With("target_branch", pr.TargetBranch, "head_sha", pr.HeadSHA)
	if pr.Merged {
		return nil, &domain.ForgePRAlreadyMergedError{MergeSHA: pr.MergeSHA}
	}
	if pr.State == domain.ForgePRStateClosed && in.Comment == "" {
		logger.Info("forge pr close", "already_closed", true)
		return pr, nil
	}
	closed, err := prs.ClosePullRequest(ctx, ref, number, domain.ForgePRCloseRequest{Comment: in.Comment})
	if err != nil {
		logger.Warn("forge refused to close pull request", "err", err)
		return nil, err
	}
	logger.Info("forge pr close", "already_closed", false, "commented", in.Comment != "")
	return closed, nil
}

// refuseContributionMerge returns why a repository that contributes through a fork can't
// merge upstream, without asking the forge, and nil for other repositories.
func (d *Backend) refuseContributionMerge(ctx context.Context, name string, authorize ForgePRAuthorizer) error {
	repo, err := d.store.GetRepoByName(ctx, sanitize.Repo(name))
	if errors.Is(err, domain.ErrNotFound) {
		return nil // forgePRContext says so
	}
	if err != nil {
		return err
	}
	c, err := d.contributionOf(ctx, repo.ID)
	if err != nil || c == nil {
		return err
	}
	if err := requireOnBranch(authorize, "pr:merge", c.UpstreamBaseRef); err != nil {
		return err
	}
	return d.checkMergeCeiling(ctx, repo.Name, branchWrite{change: domain.BranchMerge, branch: c.UpstreamBaseRef}, d.CeilingCaller(ctx))
}

// MergeForgePullRequest merges a pull request of a repository's upstream
// whose head is in.HeadSHA. The caller needs pr:merge on its target branch, and
// the merge ceiling of the repository applies to the caller in ctx.
// Merging a pull request that is already merged at in.HeadSHA succeeds with
// AlreadyMerged set, so retries are safe. After the merge the source branch
// is deleted if asked, and the base branch synced if the repository syncs
// automatically; neither failure fails the merge.
func (d *Backend) MergeForgePullRequest(ctx context.Context, name string, number int, in ForgePRMergeInput, actor ForgePRActor, authorize ForgePRAuthorizer) (*ForgePRMergeOutput, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	if in.HeadSHA == "" {
		return nil, invalidPR("head_sha is required")
	}
	if !commitSHA.MatchString(in.HeadSHA) {
		return nil, invalidPR("%q is not a commit sha", in.HeadSHA)
	}
	in.MergeMethod = domain.MergeMethod(strings.ToLower(strings.TrimSpace(string(in.MergeMethod))))
	switch in.MergeMethod {
	case "", domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase:
	default:
		return nil, invalidPR("merge_method must be merge, squash or rebase, not %q", in.MergeMethod)
	}
	if err := d.refuseContributionMerge(ctx, name, authorize); err != nil {
		return nil, err
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	fctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	pr, err := fetchAuthorizedPR(fctx, prs, ref, number, "pr:merge", authorize)
	if err != nil {
		return nil, err
	}
	if err := d.checkMergeCeiling(ctx, repo.Name, branchWrite{
		change: domain.BranchMerge, branch: pr.TargetBranch,
		upstreamDefault: func() string { return d.forgeDefaultBranch(fctx, ref) },
	}, d.CeilingCaller(ctx)); err != nil {
		return nil, err
	}
	out := &ForgePRMergeOutput{Repo: repo.Name, Upstream: ref.String(), Number: number, TargetBranch: pr.TargetBranch}
	logger := d.logger.With(d.prAudit("merge", repo, ref, number, actor)...).With("target_branch", pr.TargetBranch, "head_sha", in.HeadSHA)

	if pr.Merged {
		return d.alreadyMerged(ctx, fctx, prs, repo, ref, pr, in, out, actor, logger)
	}
	if pr.State != domain.ForgePRStateOpen {
		return nil, fmt.Errorf("%w: pull request #%d is %s", domain.ErrForgePRNotMergeable, number, pr.State)
	}
	if pr.Draft {
		return nil, fmt.Errorf("%w: pull request #%d is a draft", domain.ErrForgePRNotMergeable, number)
	}
	if !sameSHA(pr.HeadSHA, in.HeadSHA) {
		return nil, &domain.ForgePRHeadMismatchError{Expected: in.HeadSHA, Actual: pr.HeadSHA}
	}

	if _, needed, err := d.leadApproves(ctx, repo.Name, pr.TargetBranch, d.forgeDefaultBranch(fctx, ref)); err != nil {
		return nil, err
	} else if needed {
		verdicts, err := upstreamVerdicts(fctx, prs, ref, number)
		if err != nil {
			return nil, err
		}
		if err := domain.CheckReviewed(verdicts, pr.Author, pr.HeadSHA); err != nil {
			return nil, err
		}
		if err := d.checkUpstreamChecks(fctx, repo, pr.TargetBranch, pr.HeadSHA); err != nil {
			return nil, err
		}
	}

	repo.ApplyDefaultMergePolicy()
	method := in.MergeMethod
	if method == "" {
		for _, m := range []domain.MergeMethod{domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase} {
			if repo.AllowsMergeMethod(m) {
				method = m
				break
			}
		}
	} else if !repo.AllowsMergeMethod(method) {
		return nil, fmt.Errorf("%w: %s merges are not allowed on %s", domain.ErrForgePRMergeMethodNotAllowed, method, repo.Name)
	}
	logger = logger.With("merge_method", method)

	res, err := prs.MergePullRequest(fctx, ref, number, domain.ForgePRMergeRequest{
		HeadSHA: pr.HeadSHA, MergeMethod: method, CommitTitle: in.CommitTitle, CommitMessage: in.CommitMessage,
	})
	if errors.Is(err, domain.ErrForgePRAlreadyMerged) {
		// Merged concurrently: a retry if at the same head, else not ours.
		again, gerr := prs.GetPullRequest(fctx, ref, number)
		if gerr != nil || !again.Merged {
			logger.Warn("forge refused pull request merge", "err", err)
			return nil, err
		}
		return d.alreadyMerged(ctx, fctx, prs, repo, ref, again, in, out, actor, logger)
	}
	if err != nil {
		logger.Warn("forge refused pull request merge", "err", err)
		return nil, err
	}
	pr.MergeSHA = res.SHA
	out.SHA, out.Merged, out.Message, out.MergeMethod = res.SHA, true, res.Message, method
	if out.Message == "" {
		out.Message = "Pull request merged"
	}
	d.afterMerge(ctx, fctx, prs, repo, ref, pr, in, out, actor)
	logger.Info("forge pr merge", "merge_sha", out.SHA, "already_merged", false, "base_synced", out.BaseSynced, "branch_deleted", out.BranchDeleted)
	return out, nil
}

// forgeDefaultBranch returns the default branch of a repository on the forge, or
// "" if it can't be read.
func (d *Backend) forgeDefaultBranch(ctx context.Context, ref domain.ForgeRepoRef) string {
	f, err := d.forge(ref)
	if err != nil {
		return ""
	}
	s, err := f.GetRepoSettings(ctx, ref)
	if err != nil || s == nil || s.DefaultBranch == nil {
		return ""
	}
	return *s.DefaultBranch
}

// alreadyMerged answers a merge of a pull request that is merged already:
// idempotently if it was merged at the pinned head, else as a mismatch, so an
// unapproved merge at another head is never taken for a retry.
func (d *Backend) alreadyMerged(ctx, fctx context.Context, prs domain.ForgePRs, repo *domain.Repo, ref domain.ForgeRepoRef, pr *domain.ForgePR, in ForgePRMergeInput, out *ForgePRMergeOutput, actor ForgePRActor, logger *log.Logger) (*ForgePRMergeOutput, error) {
	if !sameSHA(pr.HeadSHA, in.HeadSHA) {
		logger.Warn("forge pr merge: merged at another head", "actual_head_sha", pr.HeadSHA, "merge_sha", pr.MergeSHA)
		return nil, &domain.ForgePRHeadMismatchError{Expected: in.HeadSHA, Actual: pr.HeadSHA}
	}
	out.SHA, out.Merged, out.AlreadyMerged, out.Message = pr.MergeSHA, true, true, "Pull request already merged"
	d.afterMerge(ctx, fctx, prs, repo, ref, pr, in, out, actor)
	logger.Info("forge pr merge", "merge_sha", out.SHA, "already_merged", true, "base_synced", out.BaseSynced, "branch_deleted", out.BranchDeleted)
	return out, nil
}

// afterMerge marks the local pull request of the same branches merged,
// deletes the source branch if asked and syncs the base branch of auto-sync
// repositories. Failures are reported in out or logged, not returned.
func (d *Backend) afterMerge(ctx, fctx context.Context, prs domain.ForgePRs, repo *domain.Repo, ref domain.ForgeRepoRef, pr *domain.ForgePR, in ForgePRMergeInput, out *ForgePRMergeOutput, actor ForgePRActor) {
	// Before the sync, so the local pull request keeps the base branch as it
	// was before the merge; the ancestry check of the sync then finds nothing.
	var method *domain.MergeMethod
	if out.MergeMethod != "" {
		m := out.MergeMethod
		method = &m
	}
	mergedAt := time.Now()
	if pr.MergedAt != nil {
		mergedAt = *pr.MergedAt
	}
	out.LocalPullRequestsMerged = d.ReconcileMergedPullRequestsByUpstreamPR(ctx, repo, UpstreamMergedPR{
		SourceBranch: pr.SourceBranch, TargetBranch: pr.TargetBranch, HeadSHA: pr.HeadSHA,
		Fork: !sameRepoPR(pr, ref), MergeMethod: method, MergedAt: mergedAt,
	}, d.localIdentity(ctx, actor.ActorID))
	if in.DeleteBranch {
		out.BranchDeleted, out.BranchDeleteWarning = d.deleteMergedBranch(fctx, prs, repo, ref, pr)
		out.LocalBranchDeleted = d.deleteMergedLocalBranch(ctx, repo, ref, pr)
	}
	if repo.UpstreamSyncMode == domain.UpstreamSyncAuto {
		out.BaseSynced = d.AutoSyncUpstream(ctx, repo.Name, AutoSyncMerge)
		if !out.BaseSynced {
			d.logger.Warn("base branch sync after upstream pull request merge failed", "repo", repo.Name, "pr_number", pr.Number)
		}
	}
}

// sameRepoPR reports whether the source branch of pr lives in the upstream
// repository itself rather than in a fork.
func sameRepoPR(pr *domain.ForgePR, ref domain.ForgeRepoRef) bool {
	return strings.EqualFold(pr.HeadRepo, ref.Owner+"/"+ref.Name)
}

// deleteMergedLocalBranch deletes the local copy of the source branch of a
// merged same-repository pull request, if it is not a base branch, still is
// at the merged head and no open local pull request comes from it. Failures
// are logged; it reports whether the branch was deleted.
func (d *Backend) deleteMergedLocalBranch(ctx context.Context, repo *domain.Repo, ref domain.ForgeRepoRef, pr *domain.ForgePR) bool {
	src := pr.SourceBranch
	if src == "" || !sameRepoPR(pr, ref) || src == pr.TargetBranch || pr.HeadSHA == "" {
		return false
	}
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		d.logger.Warn("local branch not deleted: repository not found", "repo", repo.Name, "branch", src, "err", err)
		return false
	}
	if src == r.DefaultBranch() {
		return false
	}
	logger := d.logger.With("repo", repo.Name, "pr_number", pr.Number, "branch", src, "head_sha", pr.HeadSHA)
	status := domain.PullRequestStatusOpen
	open, err := d.store.ListPullRequests(ctx, repo.ID, domain.PullRequestListOptions{Status: &status})
	if err != nil {
		logger.Warn("local branch not deleted: listing open pull requests failed", "err", err)
		return false
	}
	for _, lp := range open {
		if lp.Status == domain.PullRequestStatusOpen && lp.SourceBranch == src {
			logger.Info("local branch not deleted: an open pull request comes from it", "local_pr_number", lp.Number)
			return false
		}
	}
	head, err := r.ResolveCommit(ctx, "refs/heads/"+src)
	if err != nil {
		logger.Info("local branch not deleted: not found", "err", err)
		return false
	}
	if !strings.EqualFold(head, pr.HeadSHA) {
		logger.Info("local branch not deleted: it moved past the merged head", "local_head", head)
		return false
	}
	if err := d.checkMergeCeiling(ctx, repo.Name, branchWrite{change: domain.BranchPush, branch: src}, d.CeilingCaller(ctx)); err != nil {
		logger.Info("local branch not deleted", "err", err)
		return false
	}
	if err := r.DeleteRefCAS(ctx, "refs/heads/"+src, head); err != nil {
		logger.Warn("local branch not deleted", "err", err)
		return false
	}
	d.cache.Delete(repo.Name)
	logger.Info("deleted local branch of merged upstream pull request")
	return true
}

// deleteMergedBranch deletes the source branch of a merged pull request if it
// is a branch of the upstream repository and not a base branch.
func (d *Backend) deleteMergedBranch(ctx context.Context, prs domain.ForgePRs, repo *domain.Repo, ref domain.ForgeRepoRef, pr *domain.ForgePR) (bool, string) {
	src := pr.SourceBranch
	switch {
	case src == "":
		return false, "branch not deleted: the pull request has no source branch"
	case !sameRepoPR(pr, ref):
		return false, "branch not deleted: the source branch is in another repository (a fork)"
	case src == pr.TargetBranch:
		return false, "branch not deleted: the source branch is the target branch"
	case src == d.defaultBranch(repo.Name):
		return false, "branch not deleted: the source branch is the default branch"
	}
	if err := d.checkMergeCeiling(ctx, repo.Name, branchWrite{
		change: domain.BranchPublish, branch: src,
		upstreamDefault: func() string { return d.forgeDefaultBranch(ctx, ref) },
	}, d.CeilingCaller(ctx)); err != nil {
		return false, fmt.Sprintf("branch %s not deleted: %v", src, err)
	}
	err := prs.DeleteBranch(ctx, ref, src)
	if err == nil || errors.Is(err, domain.ErrForgeNotFound) {
		return true, ""
	}
	d.logger.Warn("failed to delete merged pull request branch", "repo", repo.Name, "upstream", ref.String(), "pr_number", pr.Number, "branch", src, "err", err)
	return false, fmt.Sprintf("branch %s not deleted: %v", src, err)
}

// defaultBranch returns the default branch of the local repository, or "".
func (d *Backend) defaultBranch(name string) string {
	r, err := d.OpenRepo(name)
	if err != nil {
		return ""
	}
	return r.DefaultBranch()
}

func sameSHA(a, b string) bool {
	return a != "" && strings.EqualFold(a, b)
}

// ForgePullRequestDiff returns the structured diff of a pull request of a
// repository's upstream. When the local repository has both its base and
// head commits the diff is computed locally (three-dot, or direct without
// common history); otherwise, e.g. for unsynced or fork pull requests, it
// is built from the forge's per-file patches.
func (d *Backend) ForgePullRequestDiff(ctx context.Context, name string, number int, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	if err := checkPRNumber(number); err != nil {
		return nil, err
	}
	repo, ref, prs, err := d.forgePRContext(ctx, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, forgeReadTimeout)
	defer cancel()
	pr, err := prs.GetPullRequest(ctx, ref, number)
	if err != nil {
		return nil, err
	}
	if r, err := d.OpenRepo(repo.Name); err == nil && pr.BaseSHA != "" && pr.HeadSHA != "" &&
		r.HasCommit(ctx, pr.BaseSHA) && r.HasCommit(ctx, pr.HeadSHA) {
		return structuredDiff(ctx, r, pr.BaseSHA, pr.HeadSHA, true, lim)
	}
	diff, err := prs.GetPullRequestDiff(ctx, ref, number, lim)
	if err != nil {
		return nil, err
	}
	diff.BaseSHA, diff.HeadSHA = pr.BaseSHA, pr.HeadSHA
	return diff, nil
}
