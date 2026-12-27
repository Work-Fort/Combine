package backend

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

var prRef = domain.ForgeRepoRef{Host: domain.ForgeHostGitHub, Owner: "acme", Name: "app"}

type prEnv struct {
	be    *Backend
	f     *fake.Forge
	logs  *bytes.Buffer
	calls []string
}

// newPREnv is a backend whose repository org/app tracks acme/app, which holds
// the fixture pull requests, with the given merge policy and sync mode.
func newPREnv(t *testing.T, edit func(*domain.Repo)) *prEnv {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := fake.New()
	f.Put(prRef, forgetest.FixtureSettings(), forgetest.FixtureRules())
	for _, pr := range forgetest.FixturePRs(prRef) {
		f.PutPR(prRef, pr)
	}
	var logs bytes.Buffer
	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{
		Ports: testports.New(dp), Forge: f, UpstreamAllowPrivate: true,
		// Auto syncs fail fast instead of reaching GitHub.
		UpstreamAllowedHosts: []string{"127.0.0.1"},
	}, log.New(&logs))
	repo := &domain.Repo{
		Name: "org/app", UpstreamURL: "https://github.com/acme/app.git", UpstreamSyncMode: domain.UpstreamSyncManual,
		UpstreamPublicBranches: []string{"main"},
	}
	repo.ApplyDefaultMergePolicy()
	if edit != nil {
		edit(repo)
	}
	if err := st.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	return &prEnv{be: be, f: f, logs: &logs}
}

// allow grants caps on any branch, recording each check.
func (e *prEnv) allow(caps ...string) ForgePRAuthorizer {
	return func(capability, branch string) (bool, error) {
		e.calls = append(e.calls, capability+"@"+branch)
		for _, c := range caps {
			if c == capability {
				return true, nil
			}
		}
		return false, nil
	}
}

var bot = ForgePRActor{ActorID: "u-1", ActorName: "flow-bot", OnBehalfOf: "combine-lead"}

func TestForgePRRead(t *testing.T) {
	e := newPREnv(t, nil)
	ctx := t.Context()
	pr, err := e.be.ForgePullRequest(ctx, "org/app", forgetest.PROpen)
	if err != nil || pr.HeadSHA != forgetest.PRHeadSHA {
		t.Fatalf("ForgePullRequest = %+v, %v", pr, err)
	}
	if _, err := e.be.ForgePullRequest(ctx, "org/app", 0); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
		t.Errorf("PR 0 = %v", err)
	}
	if _, err := e.be.ForgePullRequest(ctx, "org/nope", 1); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("unknown repo = %v", err)
	}
	list, err := e.be.ForgePullRequests(ctx, "org/app", "")
	if err != nil || list.State != "open" || len(list.PullRequests) != 3 || list.Upstream != "github.com/acme/app" {
		t.Fatalf("ForgePullRequests = %+v, %v", list, err)
	}
	if list, err := e.be.ForgePullRequests(ctx, "org/app", "CLOSED"); err != nil || len(list.PullRequests) != 2 {
		t.Errorf("closed = %+v, %v", list, err)
	}
	if _, err := e.be.ForgePullRequests(ctx, "org/app", "merged"); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
		t.Errorf("bad state = %v", err)
	}
	e.f.DenyPRs(prRef, "pull_requests:read")
	if _, err := e.be.ForgePullRequest(ctx, "org/app", 1); !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("denied = %v", err)
	}
}

func TestForgePRReview(t *testing.T) {
	e := newPREnv(t, nil)
	ctx := t.Context()
	review := func(in ForgePRReviewInput, authz ForgePRAuthorizer) error {
		_, err := e.be.ReviewForgePullRequest(ctx, "org/app", forgetest.PROpen, in, bot, authz)
		return err
	}
	for _, in := range []ForgePRReviewInput{
		{Event: "LGTM"},
		{Event: "comment"},
		{Event: "request-changes", Body: "  "},
		{Event: "approve", HeadSHA: "main"},
	} {
		if err := review(in, e.allow("pr:write")); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("review %+v = %v, want invalid", in, err)
		}
	}
	if err := review(ForgePRReviewInput{Event: "approve"}, e.allow("pr:read")); !errors.Is(err, ErrForgePRForbidden) {
		t.Errorf("review without pr:write = %v", err)
	}
	if e.calls[len(e.calls)-1] != "pr:write@main" {
		t.Errorf("checked %v, want pr:write on the target branch", e.calls)
	}
	var mismatch *domain.ForgePRHeadMismatchError
	if err := review(ForgePRReviewInput{Event: "approve", HeadSHA: forgetest.PROtherHeadSHA}, e.allow("pr:write")); !errors.As(err, &mismatch) || mismatch.Actual != forgetest.PRHeadSHA {
		t.Errorf("review at another head = %v", err)
	}
	if len(e.f.PRReviews(prRef, forgetest.PROpen)) != 0 {
		t.Fatal("refused reviews reached the forge")
	}
	if err := review(ForgePRReviewInput{Event: "request-changes", Body: "Please pin it", HeadSHA: forgetest.PRHeadSHA}, e.allow("pr:write")); err != nil {
		t.Fatal(err)
	}
	got := e.f.PRReviews(prRef, forgetest.PROpen)
	// The body goes to the forge verbatim: no actor or on-behalf-of.
	if len(got) != 1 || got[0].Event != "REQUEST_CHANGES" || got[0].Body != "Please pin it" {
		t.Errorf("forge reviews = %+v", got)
	}
	if out := e.logs.String(); !strings.Contains(out, "on_behalf_of=combine-lead") || !strings.Contains(out, "actor_name=flow-bot") {
		t.Errorf("audit log lacks the actor: %s", out)
	}
}

func TestForgePRUpdate(t *testing.T) {
	e := newPREnv(t, nil)
	ctx := t.Context()
	update := func(n int, in ForgePRUpdateInput, authz ForgePRAuthorizer) (*domain.ForgePR, error) {
		return e.be.UpdateForgePullRequest(ctx, "org/app", n, in, bot, authz)
	}
	on := func(branches ...string) ForgePRAuthorizer {
		return func(capability, branch string) (bool, error) {
			return capability == "pr:write" && slices.Contains(branches, branch), nil
		}
	}
	ptr := func(s string) *string { return &s }

	for name, in := range map[string]ForgePRUpdateInput{
		"nothing": {}, "empty base": {Base: ptr(" ")}, "empty title": {Title: ptr("")},
	} {
		if _, err := update(forgetest.PROpen, in, e.allow("pr:write")); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("%s = %v, want invalid", name, err)
		}
	}
	if _, err := update(forgetest.PROpen, ForgePRUpdateInput{Base: ptr("refs/heads/release/1")}, e.allow("pr:write")); !errors.Is(err, ErrUpstreamValidation) {
		t.Errorf("full ref as base = %v, want invalid", err)
	}

	// pr:write is needed on the current and the new target branch.
	for name, authz := range map[string]ForgePRAuthorizer{
		"no pr:write": e.allow("pr:read"), "only the current branch": on("main"), "only the new branch": on("release/1"), "no authorizer": nil,
	} {
		if _, err := update(forgetest.PROpen, ForgePRUpdateInput{Base: ptr("release/1"), Title: ptr("New")}, authz); !errors.Is(err, ErrForgePRForbidden) {
			t.Errorf("%s = %v, want forbidden", name, err)
		}
	}
	if pr := e.f.PR(prRef, forgetest.PROpen); pr.TargetBranch != "main" || pr.Title != "Open" {
		t.Fatalf("refused updates reached the forge: %+v", pr)
	}

	pr, err := update(forgetest.PROpen, ForgePRUpdateInput{Title: ptr("New"), Body: ptr("")}, on("main"))
	if err != nil || pr.Title != "New" || pr.Body != "" || pr.TargetBranch != "main" {
		t.Fatalf("update = %+v, %v", pr, err)
	}
	pr, err = update(forgetest.PROpen, ForgePRUpdateInput{Base: ptr(" release/1 ")}, on("main", "release/1"))
	if err != nil || pr.TargetBranch != "release/1" || pr.Title != "New" {
		t.Fatalf("new base = %+v, %v", pr, err)
	}
	if out := e.logs.String(); !strings.Contains(out, "forge_pr_update") || !strings.Contains(out, "on_behalf_of=combine-lead") || !strings.Contains(out, "new_target_branch=release/1") {
		t.Errorf("audit log = %s", out)
	}
	if got := e.f.PR(prRef, forgetest.PROpen); strings.Contains(got.Title+got.Body, "combine-lead") || len(e.f.PRComments(prRef, forgetest.PROpen)) != 0 {
		t.Errorf("on_behalf_of reached the forge: %+v", got)
	}
	if _, err := update(forgetest.PRClosed, ForgePRUpdateInput{Base: ptr("release/1")}, e.allow("pr:write")); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
		t.Errorf("new base of a closed PR = %v", err)
	}
	if _, err := update(99, ForgePRUpdateInput{Title: ptr("x")}, e.allow("pr:write")); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown PR = %v", err)
	}
}

func TestForgePRClose(t *testing.T) {
	e := newPREnv(t, nil)
	ctx := t.Context()
	closePR := func(n int, comment string, authz ForgePRAuthorizer) (*domain.ForgePR, error) {
		return e.be.CloseForgePullRequest(ctx, "org/app", n, ForgePRCloseInput{Comment: comment}, bot, authz)
	}
	if _, err := closePR(forgetest.PROpen, "", e.allow("pr:read")); !errors.Is(err, ErrForgePRForbidden) {
		t.Errorf("close without pr:write = %v", err)
	}
	var already *domain.ForgePRAlreadyMergedError
	if _, err := closePR(forgetest.PRMerged, "", e.allow("pr:write")); !errors.As(err, &already) || already.MergeSHA != forgetest.PRMergeCommit {
		t.Errorf("close of a merged PR = %v", err)
	}
	if pr, err := closePR(forgetest.PRClosed, "", e.allow("pr:write")); err != nil || pr.State != "closed" {
		t.Errorf("close of a closed PR = %+v, %v", pr, err)
	}
	pr, err := closePR(forgetest.PROpen, "Superseded by #9", e.allow("pr:write"))
	if err != nil || pr.State != "closed" {
		t.Fatalf("close = %+v, %v", pr, err)
	}
	if got := e.f.PRComments(prRef, forgetest.PROpen); len(got) != 1 || got[0] != "Superseded by #9" {
		t.Errorf("comments = %q", got)
	}
}

func TestForgePRMerge(t *testing.T) {
	ctx := t.Context()
	merge := func(e *prEnv, n int, in ForgePRMergeInput, authz ForgePRAuthorizer) (*ForgePRMergeOutput, error) {
		return e.be.MergeForgePullRequest(ctx, "org/app", n, in, bot, authz)
	}
	head := forgetest.PRHeadSHA

	t.Run("Validation", func(t *testing.T) {
		e := newPREnv(t, nil)
		for _, in := range []ForgePRMergeInput{{}, {HeadSHA: "main"}, {HeadSHA: head, MergeMethod: "fast-forward"}} {
			if _, err := merge(e, forgetest.PROpen, in, e.allow("pr:merge")); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
				t.Errorf("merge %+v = %v, want invalid", in, err)
			}
		}
		if _, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:write")); !errors.Is(err, ErrForgePRForbidden) {
			t.Errorf("merge without pr:merge = %v", err)
		}
		if e.calls[len(e.calls)-1] != "pr:merge@main" {
			t.Errorf("checked %v, want pr:merge on the target branch", e.calls)
		}
		for _, n := range []int{forgetest.PRDraft, forgetest.PRClosed} {
			if _, err := merge(e, n, ForgePRMergeInput{HeadSHA: forgetest.PROtherHeadSHA}, e.allow("pr:merge")); !errors.Is(err, domain.ErrForgePRNotMergeable) {
				t.Errorf("merge of #%d = %v, want not mergeable", n, err)
			}
		}
		var mismatch *domain.ForgePRHeadMismatchError
		if _, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: forgetest.PROtherHeadSHA}, e.allow("pr:merge")); !errors.As(err, &mismatch) || mismatch.Actual != head {
			t.Errorf("merge at another head = %v", err)
		}
		// Squash is off by default.
		if _, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head, MergeMethod: "squash"}, e.allow("pr:merge")); !errors.Is(err, domain.ErrForgePRMergeMethodNotAllowed) {
			t.Errorf("squash = %v", err)
		}
		if len(e.f.PRMerges(prRef, forgetest.PROpen)) != 0 {
			t.Fatal("refused merges reached the forge")
		}
	})

	t.Run("DefaultMethod", func(t *testing.T) {
		e := newPREnv(t, func(r *domain.Repo) { r.AllowMergeCommit, r.AllowSquashMerge, r.AllowRebaseMerge = false, true, true })
		out, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head, CommitTitle: "Bump x (#1)"}, e.allow("pr:merge"))
		if err != nil {
			t.Fatal(err)
		}
		if !out.Merged || out.AlreadyMerged || out.MergeMethod != "squash" || out.SHA == "" || out.Number != 1 || out.TargetBranch != "main" || out.BaseSynced || out.BranchDeleted {
			t.Errorf("merge = %+v", out)
		}
		got := e.f.PRMerges(prRef, forgetest.PROpen)
		if len(got) != 1 || got[0].CommitTitle != "Bump x (#1)" || got[0].CommitMessage != "" || got[0].HeadSHA != head {
			t.Errorf("forge merges = %+v", got)
		}
		if !e.f.HasBranch(prRef, "feature/a") {
			t.Error("deleted the branch without delete_branch")
		}
		// A retry at the same head is idempotent and merges nothing more.
		again, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:merge"))
		if err != nil || !again.Merged || !again.AlreadyMerged || again.SHA != out.SHA {
			t.Errorf("retry = %+v, %v", again, err)
		}
		if len(e.f.PRMerges(prRef, forgetest.PROpen)) != 1 {
			t.Error("the retry merged again")
		}
		if logs := e.logs.String(); !strings.Contains(logs, "forge pr merge") || !strings.Contains(logs, "merge_sha="+out.SHA) || !strings.Contains(logs, "on_behalf_of=combine-lead") {
			t.Errorf("audit log = %s", logs)
		}
	})

	t.Run("AlreadyMerged", func(t *testing.T) {
		e := newPREnv(t, nil)
		out, err := merge(e, forgetest.PRMerged, ForgePRMergeInput{HeadSHA: forgetest.PRMergedSHA}, e.allow("pr:merge"))
		if err != nil || !out.AlreadyMerged || out.SHA != forgetest.PRMergeCommit || out.Message != "Pull request already merged" {
			t.Errorf("merged at the same head = %+v, %v", out, err)
		}
		// Merged by someone else at another head: never taken for a retry.
		var mismatch *domain.ForgePRHeadMismatchError
		if _, err := merge(e, forgetest.PRMerged, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:merge")); !errors.As(err, &mismatch) || mismatch.Actual != forgetest.PRMergedSHA {
			t.Errorf("merged at another head = %v", err)
		}
	})

	t.Run("ConcurrentMerge", func(t *testing.T) {
		for _, tc := range []struct {
			name, mergedHead string
			ok               bool
		}{{"SameHead", head, true}, {"OtherHead", forgetest.PROtherHeadSHA, false}} {
			t.Run(tc.name, func(t *testing.T) {
				e := newPREnv(t, nil)
				e.f.SetPRMergeHook(prRef, func(pr *domain.ForgePR) error {
					pr.Merged, pr.State, pr.HeadSHA, pr.MergeSHA = true, "closed", tc.mergedHead, "cafe"
					return &domain.ForgePRAlreadyMergedError{MergeSHA: "cafe"}
				})
				out, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:merge"))
				if tc.ok && (err != nil || !out.AlreadyMerged || out.SHA != "cafe") {
					t.Errorf("concurrent merge at the same head = %+v, %v", out, err)
				}
				if !tc.ok && !errors.Is(err, domain.ErrForgePRHeadMismatch) {
					t.Errorf("concurrent merge at another head = %+v, %v", out, err)
				}
			})
		}
	})

	t.Run("DeleteBranch", func(t *testing.T) {
		e := newPREnv(t, nil)
		out, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head, DeleteBranch: true}, e.allow("pr:merge"))
		if err != nil || !out.BranchDeleted || out.BranchDeleteWarning != "" || e.f.HasBranch(prRef, "feature/a") {
			t.Fatalf("merge with delete_branch = %+v, %v", out, err)
		}
		// Deleted already: the retry still reports it deleted.
		if out, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head, DeleteBranch: true}, e.allow("pr:merge")); err != nil || !out.BranchDeleted {
			t.Errorf("retry = %+v, %v", out, err)
		}

		// A fork's branch, here even named like the base, is left alone.
		out, err = merge(e, forgetest.PRFork, ForgePRMergeInput{HeadSHA: forgetest.PROtherHeadSHA, DeleteBranch: true}, e.allow("pr:merge"))
		if err != nil || out.BranchDeleted || !strings.Contains(out.BranchDeleteWarning, "fork") {
			t.Errorf("fork merge = %+v, %v", out, err)
		}

		// Delete failures do not fail the merge.
		e = newPREnv(t, nil)
		e.f.SetDeleteBranchError(prRef, &domain.ForgePermissionError{Permission: "contents:write"})
		out, err = merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head, DeleteBranch: true}, e.allow("pr:merge"))
		if err != nil || !out.Merged || out.BranchDeleted || !strings.Contains(out.BranchDeleteWarning, "contents:write") {
			t.Errorf("merge with a failing delete = %+v, %v", out, err)
		}
	})

	t.Run("SameRepoBaseBranch", func(t *testing.T) {
		e := newPREnv(t, nil)
		pr := forgetest.FixturePRs(prRef)[0]
		pr.Number, pr.SourceBranch = 6, "main"
		e.f.PutPR(prRef, pr)
		out, err := merge(e, 6, ForgePRMergeInput{HeadSHA: head, DeleteBranch: true}, e.allow("pr:merge"))
		if err != nil || out.BranchDeleted || !strings.Contains(out.BranchDeleteWarning, "target branch") || !e.f.HasBranch(prRef, "main") {
			t.Errorf("merge from the base branch = %+v, %v", out, err)
		}
	})

	t.Run("AutoSync", func(t *testing.T) {
		counter := upstreamAutoSyncsTotal.WithLabelValues(AutoSyncMerge, "error")
		before := testutil.ToFloat64(counter)
		e := newPREnv(t, nil)
		if _, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:merge")); err != nil {
			t.Fatal(err)
		}
		if got := testutil.ToFloat64(counter); got != before {
			t.Errorf("a manual-sync repository was synced (%v -> %v)", before, got)
		}

		e = newPREnv(t, func(r *domain.Repo) { r.UpstreamSyncMode = domain.UpstreamSyncAuto })
		out, err := merge(e, forgetest.PROpen, ForgePRMergeInput{HeadSHA: head}, e.allow("pr:merge"))
		if err != nil || !out.Merged {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		// The sync ran and failed (GitHub is not reachable here), which
		// does not fail the merge.
		if got := testutil.ToFloat64(counter); got != before+1 || out.BaseSynced {
			t.Errorf("auto sync: counter %v -> %v, base_synced %v", before, got, out.BaseSynced)
		}
	})
}
