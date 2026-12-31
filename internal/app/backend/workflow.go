package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/app/grants"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sanitize"
)

// This file has the writes for work items (package workflow). Who acts is the caller in
// the context. With a grant, everything on the forge uses its token and nothing else.

// Write tells who keeps the record of a write when it is sent and when it is certain
// that it didn't happen. In between its outcome is unknown.
type Write struct {
	// Sent gets the commit that the branch was at, for a merge here. If it fails,
	// nothing is sent.
	Sent    func(base string) error
	Refused func()
}

// WriteRefused reports whether err is an answer of a forge that says that it did not
// do what it was asked. After any other error nobody knows.
func WriteRefused(err error) bool {
	var refused *domain.ForgeRefusedError
	if errors.As(err, &refused) {
		return true
	}
	for _, no := range []error{
		domain.ErrInvalidForgePRRequest, domain.ErrForgeAccessDenied, domain.ErrForgeNotFound, domain.ErrForgePRNotMergeable,
		domain.ErrForgePRMergeMethodNotAllowed, domain.ErrForgePRHeadMismatch, domain.ErrForgePRAlreadyMerged, domain.ErrUnsupported,
	} {
		if errors.Is(err, no) {
			return true
		}
	}
	return false
}

// CheckSource returns a HeadMovedError unless commit is on the branch source here.
func (d *Backend) CheckSource(ctx context.Context, name, source, commit string) error {
	r, err := d.OpenRepo(name)
	if err != nil {
		return err
	}
	tip, err := r.ResolveCommit(ctx, "refs/heads/"+source)
	if errors.Is(err, domain.ErrRevisionNotExist) {
		return &domain.HeadMovedError{Expected: commit}
	}
	if err != nil || tip == commit {
		return err
	}
	if r.HasCommit(ctx, commit) {
		if ok, err := r.IsAncestor(ctx, commit, tip); err != nil || ok {
			return err
		}
	}
	return &domain.HeadMovedError{Expected: commit, Actual: tip}
}

// CheckPublishTarget returns a MergeCeilingError if a branch of the repository on the
// forge may not be written for a work item: never the default branch or one that syncs
// with it, unless first says that it is the first push there. The first push is one to
// the main branch for the merge ceiling. forgeDefault is empty as long as nobody asked
// the forge for its default branch: PublishByGrant checks again with the answer.
func (d *Backend) CheckPublishTarget(ctx context.Context, name, branch, forgeDefault string, first bool) error {
	repo, err := d.store.GetRepoByName(ctx, sanitize.Repo(name))
	if err != nil {
		return err
	}
	main := d.isMainBranch(repo, branch) || branch == forgeDefault || branch == "main" || branch == "master"
	if main && !first {
		return &domain.MergeCeilingError{Reason: "The main branch only changes by a merge, never by publishing a branch."}
	}
	w := branchWrite{change: domain.BranchPublish, branch: branch}
	fork, err := d.contributionOf(ctx, repo.ID)
	if err != nil {
		return err
	}
	switch {
	case fork != nil && first:
		return &domain.MergeCeilingError{Reason: "The repository contributes through a fork, and a first push never goes there."}
	case fork != nil:
		// The branch goes to the fork, and the upstream maintainers don't decide about
		// that. PublishByGrant makes sure that it is the fork.
		w.change = domain.BranchPush
	case first:
		w.upstreamDefault = func() string { return branch }
	}
	return d.checkMergeCeiling(ctx, repo.Name, w, d.CeilingCaller(ctx))
}

// contributionOf returns the contribution of a repository, or nil without one.
func (d *Backend) contributionOf(ctx context.Context, repoID int64) (*domain.RepoContribution, error) {
	c, err := d.store.GetContribution(ctx, repoID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return c, err
}

// GrantPush is a commit to publish to a branch on a forge.
type GrantPush struct {
	Repo, Branch, Commit string
	// Expected is where the branch must be, unless it is empty.
	Expected string
	// First creates the default branch of a repository without any branch.
	First bool
}

func (d *Backend) remoteBranches(ctx context.Context, a *grants.Access, repo string) (map[string]string, error) {
	out, err := a.Git(ctx, domain.ForgeGitCall{Repo: repo, Args: domain.UpstreamRefsArgs})
	if err != nil {
		return nil, fmt.Errorf("list the branches on the forge: %w", err)
	}
	heads, _ := domain.ParseUpstreamRefs(out)
	return heads, nil
}

// PublishedAt returns the commit that a branch on the forge is at, or "".
func (d *Backend) PublishedAt(ctx context.Context, a *grants.Access, repo, branch string) (string, error) {
	heads, err := d.remoteBranches(ctx, a, repo)
	return heads[branch], err
}

// PublishByGrant makes a branch on the forge point at exactly p.Commit. It only ever
// moves a branch forward, from where it looked: a HeadMovedError says that the branch
// is somewhere else.
func (d *Backend) PublishByGrant(ctx context.Context, a *grants.Access, p GrantPush, w Write) error {
	repo, err := d.store.GetRepoByName(ctx, sanitize.Repo(p.Repo))
	if err != nil {
		return err
	}
	if c, err := d.contributionOf(ctx, repo.ID); err != nil {
		return err
	} else if c != nil && (a.Upstream == nil || a.Repo.ID != c.ForkRepoID) {
		return &domain.MergeCeilingError{Reason: "The repository contributes through a fork, and branches only go there."}
	}
	heads, err := d.remoteBranches(ctx, a, p.Repo)
	if err != nil {
		return err
	}
	at := heads[p.Branch]
	if at == p.Commit {
		return nil
	}
	moved := &domain.HeadMovedError{Expected: p.Expected, Actual: at}
	switch {
	case p.First && len(heads) > 0:
		return moved
	case !p.First && len(heads) == 0:
		return &domain.MergeCeilingError{Reason: "The repository on the forge has no branch yet, and the first one becomes its default branch."}
	case p.Expected != "" && at != p.Expected:
		return moved
	}
	if !p.First && a.Repo.DefaultBranch == "" {
		return &domain.MergeCeilingError{Reason: "The forge doesn't say which branch is its default branch."}
	}
	if err := d.CheckPublishTarget(ctx, p.Repo, p.Branch, a.Repo.DefaultBranch, p.First); err != nil {
		return err
	}
	if at != "" {
		r, err := d.OpenRepo(p.Repo)
		if err != nil {
			return err
		}
		if !r.HasCommit(ctx, at) {
			return moved
		}
		if ok, err := r.IsAncestor(ctx, at, p.Commit); err != nil {
			return err
		} else if !ok {
			return moved
		}
	}
	if err := w.Sent(""); err != nil {
		return err
	}
	_, perr := a.Git(ctx, domain.ForgeGitCall{Repo: p.Repo, Args: domain.PushUpstreamArgs(p.Commit, p.Branch, at)})
	if perr == nil {
		return nil
	}
	now, err := d.PublishedAt(ctx, a, p.Repo, p.Branch)
	switch {
	case err != nil:
		return errors.Join(perr, err)
	case now == p.Commit:
		return nil
	case now != at:
		// The push needs the branch to be where it was, so it can't happen any more.
		w.Refused()
		return &domain.HeadMovedError{Expected: p.Expected, Actual: now}
	case strings.Contains(perr.Error(), "rejected]"):
		w.Refused()
		d.logger.Warn("a forge refused a push for a work item", "repo", p.Repo, "branch", p.Branch, "err", perr)
		return &domain.MergeCeilingError{Reason: "The forge refused the push. Its rules may protect this branch."}
	}
	return perr
}

// WorkflowMerge is a merge for a work item.
type WorkflowMerge struct {
	Number int64
	// Base is the target branch and HeadSHA the commit that was reviewed.
	Base, HeadSHA string
	// Method is empty for the first one that the repository allows.
	Method         domain.MergeMethod
	Title, Message string
	DeleteBranch   bool
}

// WorkflowMerged is its outcome.
type WorkflowMerged struct {
	SHA string
	// Already is whether it was merged before, at the same commit.
	Already bool
	Method  domain.MergeMethod
	// Forge is the pull request on the forge, or nil.
	Forge *domain.ForgePR
}

func mergeMethod(repo *domain.Repo, method domain.MergeMethod) (domain.MergeMethod, error) {
	r := *repo
	r.ApplyDefaultMergePolicy()
	for _, m := range []domain.MergeMethod{domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase} {
		if (method == "" || method == m) && r.AllowsMergeMethod(m) {
			return m, nil
		}
	}
	return "", fmt.Errorf("%w: %s", domain.ErrForgePRMergeMethodNotAllowed, method)
}

// CheckWorkflowMerge returns a MergeCeilingError if the caller may not merge into
// target. forgeDefault is the default branch on the forge if the merge happens there,
// or "" if that isn't known: then any branch could be it.
func (d *Backend) CheckWorkflowMerge(ctx context.Context, name, target string, onForge bool, forgeDefault string) error {
	w := branchWrite{change: domain.BranchMerge, branch: target}
	if onForge {
		w.upstreamDefault = func() string { return forgeDefault }
	}
	return d.checkMergeCeiling(ctx, name, w, d.CeilingCaller(ctx))
}

// MergedAt looks for a merge of a pull request on the forge at exactly the commit head.
// It returns nil if the pull request is open at head, and a HeadMovedError if it is at
// another commit, or was merged there: a merge at head can't happen any more then.
func (d *Backend) MergedAt(ctx context.Context, a *grants.Access, number int64, head string) (*WorkflowMerged, *domain.ForgePR, error) {
	prs, ok := a.Forge.(domain.ForgePRs)
	if !ok {
		return nil, nil, domain.Unsupported(a.Forge.Kind(), "upstream pull requests")
	}
	pr, err := prs.GetPullRequest(ctx, a.Repo.Ref, int(number))
	switch {
	case err != nil:
		return nil, nil, err
	case !sameSHA(pr.HeadSHA, head):
		return nil, pr, &domain.HeadMovedError{Expected: head, Actual: pr.HeadSHA}
	case pr.Merged:
		return &WorkflowMerged{SHA: pr.MergeSHA, Already: true, Forge: pr}, pr, nil
	}
	return nil, pr, nil
}

// MergeByGrant merges a pull request on the forge, if it still is what was reviewed and
// its checks have passed. The forge makes the last check of the commit.
func (d *Backend) MergeByGrant(ctx context.Context, a *grants.Access, repo *domain.Repo, in WorkflowMerge, w Write) (*WorkflowMerged, error) {
	done, pr, err := d.MergedAt(ctx, a, in.Number, in.HeadSHA)
	switch {
	case err != nil:
		return nil, err
	case pr.TargetBranch != in.Base:
		return nil, domain.ErrTargetChanged
	case done != nil:
		return done, nil
	case pr.State != domain.ForgePRStateOpen:
		return nil, fmt.Errorf("%w: it is %s", domain.ErrForgePRNotMergeable, pr.State)
	case pr.Draft:
		return nil, fmt.Errorf("%w: it is a draft", domain.ErrForgePRNotMergeable)
	}
	method, err := mergeMethod(repo, in.Method)
	if err != nil {
		return nil, err
	}
	prs := a.Forge.(domain.ForgePRs) // MergedAt has checked it
	_, lead, err := d.leadApproves(ctx, repo.Name, in.Base, a.Repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	if lead {
		// That whoever acts names this commit doesn't prove that somebody reviewed it.
		verdicts, err := upstreamVerdicts(ctx, prs, a.Repo.Ref, pr.Number)
		if err != nil {
			return nil, err
		}
		if err := domain.CheckReviewed(verdicts, pr.Author, in.HeadSHA); err != nil {
			return nil, err
		}
	}
	if err := checkForgeChecks(ctx, a.Forge, a.Repo.Ref, in.Base, a.Repo.DefaultBranch, in.HeadSHA); err != nil {
		if errors.Is(err, domain.ErrMergeCeiling) || ctx.Err() != nil {
			return nil, err
		}
		return nil, d.checksUnreadable(repo.Name, err)
	}
	if err := d.checkMergeCeiling(ctx, repo.Name, branchWrite{
		change: domain.BranchMerge, branch: in.Base, upstreamDefault: func() string { return a.Repo.DefaultBranch },
	}, d.CeilingCaller(ctx)); err != nil {
		return nil, err
	}
	if err := w.Sent(""); err != nil {
		return nil, err
	}
	res, merr := prs.MergePullRequest(ctx, a.Repo.Ref, int(in.Number), domain.ForgePRMergeRequest{
		HeadSHA: in.HeadSHA, MergeMethod: method, CommitTitle: in.Title, CommitMessage: in.Message,
	})
	out := &WorkflowMerged{Method: method, Forge: pr}
	if merr == nil {
		out.SHA, pr.MergeSHA, pr.Merged = res.SHA, res.SHA, true
	} else {
		done, _, err := d.MergedAt(ctx, a, in.Number, in.HeadSHA)
		switch {
		case err != nil && !WriteRefused(merr) && !errors.As(err, new(*domain.HeadMovedError)):
			return nil, errors.Join(merr, err)
		case done != nil:
			// Ours, if the answer got lost. If the forge says that somebody else was
			// faster, it was at the same commit.
			done.Already = errors.Is(merr, domain.ErrForgePRAlreadyMerged)
			done.Method = method
			out = done
		case err != nil:
			w.Refused()
			return nil, err
		case WriteRefused(merr):
			w.Refused()
			return nil, merr
		default:
			return nil, merr
		}
	}
	if in.DeleteBranch && a.Grant.Allows(domain.GrantPushBranch) && sameRepoPR(pr, a.Repo.Ref) &&
		pr.SourceBranch != pr.TargetBranch && pr.SourceBranch != a.Repo.DefaultBranch && !d.isMainBranch(repo, pr.SourceBranch) {
		if err := prs.DeleteBranch(ctx, a.Repo.Ref, pr.SourceBranch); err != nil && !errors.Is(err, domain.ErrForgeNotFound) {
			d.logger.Warn("branch of a merged pull request not deleted", "repo", repo.Name, "pr_number", in.Number, "branch", pr.SourceBranch, "err", err)
		}
	}
	return out, nil
}

// AfterForgeMerge brings Combine up to date after MergeByGrant. It must not run inside
// of a use of the grant, because the sync is another one.
func (d *Backend) AfterForgeMerge(ctx context.Context, repo *domain.Repo, m *WorkflowMerged, by string) {
	if m.Forge == nil {
		return
	}
	var method *domain.MergeMethod
	if m.Method != "" {
		method = &m.Method
	}
	at := time.Now()
	if m.Forge.MergedAt != nil {
		at = *m.Forge.MergedAt
	}
	ref, _ := domain.ForgeRepoFromURL(repo.UpstreamURL)
	d.ReconcileMergedPullRequestsByUpstreamPR(ctx, repo, UpstreamMergedPR{
		SourceBranch: m.Forge.SourceBranch, TargetBranch: m.Forge.TargetBranch, HeadSHA: m.Forge.HeadSHA,
		Fork: ref.Owner != "" && !sameRepoPR(m.Forge, ref), MergeMethod: method, MergedAt: at,
	}, d.localIdentity(ctx, by))
	if repo.UpstreamSyncMode == domain.UpstreamSyncAuto && !d.AutoSyncUpstream(ctx, repo.Name, AutoSyncMerge) {
		d.logger.Warn("base branch sync after a merge for a work item failed", "repo", repo.Name, "pr_number", m.Forge.Number)
	}
}

// MergeHere merges a pull request of Combine itself for a work item. base, unless it is
// empty, is where the target branch was before an attempt that was cut off: a merge
// since then is found and not repeated.
func (d *Backend) MergeHere(ctx context.Context, repo *domain.Repo, in WorkflowMerge, base string, by string, w Write) (*WorkflowMerged, error) {
	pr, err := d.store.GetPullRequestByNumber(ctx, repo.ID, in.Number)
	if err != nil {
		return nil, err
	}
	if pr.TargetBranch != in.Base {
		return nil, domain.ErrTargetChanged
	}
	r, err := d.OpenRepo(repo.Name)
	if err != nil {
		return nil, err
	}
	message := in.Title
	if message == "" {
		message = fmt.Sprintf("Merge pull request #%d from %s\n\n%s", pr.Number, pr.SourceBranch, pr.Title)
	}
	if in.Message != "" {
		message += "\n\n" + in.Message
	}
	method, merr := mergeMethod(repo, in.Method)
	if merr != nil {
		method = in.Method // it may have been allowed when it was merged
	}

	if pr.Status == domain.PullRequestStatusMerged {
		if !sameSHA(pr.HeadSHA, in.HeadSHA) {
			return nil, &domain.HeadMovedError{Expected: in.HeadSHA, Actual: pr.HeadSHA}
		}
		sha, err := d.findMerge(ctx, r, pr, pr.BaseSHA, message)
		return &WorkflowMerged{SHA: sha, Already: true}, err
	}
	finish := func(sha, base string) (*WorkflowMerged, error) {
		now := time.Now()
		pr.Status, pr.MergeMethod, pr.MergedAt, pr.BaseSHA, pr.HeadSHA = domain.PullRequestStatusMerged, &method, &now, base, in.HeadSHA
		actor := d.localIdentity(ctx, by)
		if actor != nil {
			pr.MergedBy = &actor.ID
		}
		if err := d.store.UpdatePullRequest(ctx, pr); err != nil {
			return nil, err
		}
		d.CloseReferencedIssues(ctx, repo, pr.Body, actor)
		if err := d.SendEvent(ctx, repo, actor, domain.PullRequestMerged{PullRequest: pr}); err != nil {
			d.logger.Warn("event of a merge not sent", "repo", repo.Name, "pr_number", pr.Number, "err", err)
		}
		return &WorkflowMerged{SHA: sha, Method: method}, nil
	}
	if base != "" {
		cut := *pr
		cut.HeadSHA, cut.MergeMethod = in.HeadSHA, &method
		if sha, err := d.findMerge(ctx, r, &cut, base, message); err != nil {
			return nil, err
		} else if sha != "" {
			return finish(sha, base)
		}
		w.Refused() // Git works here: nothing is still on its way
	}
	if pr.Status != domain.PullRequestStatusOpen {
		return nil, fmt.Errorf("%w: it is %s", domain.ErrForgePRNotMergeable, pr.Status)
	}
	if merr != nil {
		return nil, merr
	}
	head, err := r.ResolveCommit(ctx, "refs/heads/"+pr.SourceBranch)
	if err != nil && !errors.Is(err, domain.ErrRevisionNotExist) {
		return nil, err
	}
	if !sameSHA(head, in.HeadSHA) {
		return nil, &domain.HeadMovedError{Expected: in.HeadSHA, Actual: head}
	}
	if err := d.CheckMerge(ctx, repo.Name, pr.TargetBranch); err != nil {
		return nil, err
	}
	if d.IsProtectedTrunkBranch(ctx, repo, pr.TargetBranch) {
		return nil, &domain.MergeCeilingError{Reason: "This branch follows the upstream. Merge the pull request there."}
	}
	_, lead, err := d.leadApproves(ctx, repo.Name, pr.TargetBranch, "")
	if err != nil {
		return nil, err
	}
	if lead {
		verdicts, err := d.localVerdicts(ctx, pr)
		if err != nil {
			return nil, err
		}
		if err := domain.CheckReviewed(verdicts, pr.AuthorID, in.HeadSHA); err != nil {
			return nil, err
		}
	}
	if d.isMainBranch(repo, pr.TargetBranch) {
		if err := d.checkUpstreamChecks(ctx, repo, pr.TargetBranch, in.HeadSHA); err != nil {
			return nil, err
		}
	}
	if ok, err := r.IsMergeable(ctx, pr.TargetBranch, pr.SourceBranch); err != nil {
		return nil, err
	} else if !ok {
		return nil, fmt.Errorf("%w: it has conflicts", domain.ErrForgePRNotMergeable)
	}
	if base, err = r.ResolveCommit(ctx, "refs/heads/"+pr.TargetBranch); err != nil {
		return nil, err
	}
	if err := w.Sent(base); err != nil {
		return nil, err
	}
	res, err := d.MergePullRequest(ctx, repo.Name, pr.SourceBranch, pr.TargetBranch, in.HeadSHA, method, message)
	if err != nil {
		if ctx.Err() == nil {
			w.Refused()
		}
		return nil, err
	}
	out, err := finish(res.MergeCommit, base)
	if err == nil && in.DeleteBranch && !d.isMainBranch(repo, pr.SourceBranch) {
		if err := r.DeleteRefCAS(ctx, "refs/heads/"+pr.SourceBranch, in.HeadSHA); err != nil {
			d.logger.Warn("branch of a merged pull request not deleted", "repo", repo.Name, "pr_number", pr.Number, "err", err)
		}
	}
	return out, err
}

// findMerge returns the commit on the target branch since base that merged pr, or "".
func (d *Backend) findMerge(ctx context.Context, r domain.GitRepository, pr *domain.PullRequest, base, message string) (string, error) {
	if base == "" {
		return "", nil
	}
	commits, err := r.CommitLog(ctx, []string{"refs/heads/" + pr.TargetBranch, "^" + base}, "", 0, 1000)
	if err != nil {
		return "", err
	}
	source, err := r.CommitLog(ctx, []string{pr.HeadSHA, "^" + base}, "", 0, 1)
	if err != nil {
		return "", err
	}
	for _, c := range commits {
		switch {
		case pr.MergeMethod == nil:
			return "", nil
		case *pr.MergeMethod == domain.MergeMethodRebase:
			// A copy of the last commit of the branch, or that commit itself.
			if len(source) == 1 && (c.SHA == source[0].SHA || c.Message == source[0].Message && c.AuthorEmail == source[0].AuthorEmail && c.Date.Equal(source[0].Date)) {
				return c.SHA, nil
			}
		case *pr.MergeMethod == domain.MergeMethodMerge && len(c.Parents) == 2 && c.Parents[1] == pr.HeadSHA,
			*pr.MergeMethod == domain.MergeMethodSquash && strings.TrimSpace(c.Message) == strings.TrimSpace(message):
			return c.SHA, nil
		}
	}
	return "", nil
}

// CloseReferencedIssues closes the issues that the text of a merged pull request says
// it closes.
func (d *Backend) CloseReferencedIssues(ctx context.Context, repo *domain.Repo, text string, by *domain.Identity) {
	for _, num := range domain.ParseClosingKeywords(text) {
		issue, err := d.store.GetIssueByNumber(ctx, repo.ID, num)
		if err != nil || issue.Status == domain.IssueStatusClosed {
			continue
		}
		now := time.Now()
		issue.Status, issue.Resolution, issue.ClosedAt = domain.IssueStatusClosed, domain.IssueResolutionFixed, &now
		if err := d.store.UpdateIssue(ctx, issue); err != nil {
			continue
		}
		_ = d.SendEvent(ctx, repo, by, domain.IssueClosed{Issue: issue, Resolution: "fixed"})
	}
}
