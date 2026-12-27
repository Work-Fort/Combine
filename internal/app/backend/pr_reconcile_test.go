package backend

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/webhook"
)

// reconcileEnv creates local pull requests in one repository of a backend and
// records the pull_request_merged webhooks the backend sends.
type reconcileEnv struct {
	t      *testing.T
	be     *Backend
	ctx    context.Context
	repo   string
	author *domain.Identity

	mu     sync.Mutex
	merged []int64
}

func newReconcileEnv(t *testing.T, be *Backend, repo string) *reconcileEnv {
	t.Helper()
	ctx := config.WithContext(t.Context(), config.DefaultConfig())
	author, err := be.store.UpsertIdentity(ctx, "u-dev", "dev", "Dev", "user")
	if err != nil {
		t.Fatal(err)
	}
	x := &reconcileEnv{t: t, be: be, ctx: ctx, repo: repo, author: author}
	be.cfg.Ports.Webhooks = &fakeWebhooks{Webhooks: be.cfg.Ports.Webhooks, send: func(_ context.Context, payload domain.WebhookMessage) error {
		if ev, ok := payload.(webhook.PullRequestMergedEvent); ok {
			x.mu.Lock()
			defer x.mu.Unlock()
			x.merged = append(x.merged, ev.PullRequest.Number)
		}
		return nil
	}}
	return x
}

func (x *reconcileEnv) events() []int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.merged)
}

func (x *reconcileEnv) domainRepo() *domain.Repo {
	x.t.Helper()
	r, err := x.be.store.GetRepoByName(x.ctx, x.repo)
	if err != nil {
		x.t.Fatal(err)
	}
	return r
}

func (x *reconcileEnv) openPR(src, target string) *domain.PullRequest {
	x.t.Helper()
	pr := &domain.PullRequest{
		RepoID: x.domainRepo().ID, AuthorID: x.author.ID, Title: src + " into " + target,
		SourceBranch: src, TargetBranch: target, Status: domain.PullRequestStatusOpen,
	}
	if err := x.be.store.CreatePullRequest(x.ctx, pr); err != nil {
		x.t.Fatal(err)
	}
	return pr
}

func (x *reconcileEnv) pr(number int64) *domain.PullRequest {
	x.t.Helper()
	pr, err := x.be.store.GetPullRequestByNumber(x.ctx, x.domainRepo().ID, number)
	if err != nil {
		x.t.Fatal(err)
	}
	return pr
}

func (x *reconcileEnv) path() string {
	x.t.Helper()
	r, err := x.be.OpenRepo(x.repo)
	if err != nil {
		x.t.Fatal(err)
	}
	return repoDir(r)
}

// ref returns the commit a local ref is at, or "" if it does not exist.
func (x *reconcileEnv) ref(name string) string {
	x.t.Helper()
	r, err := x.be.OpenRepo(x.repo)
	if err != nil {
		x.t.Fatal(err)
	}
	oid, err := r.ResolveCommit(x.ctx, name)
	if err != nil {
		return ""
	}
	return oid
}

// fetch copies branches of a work tree into the local bare repository, the
// way a push would, but without running hooks.
func (x *reconcileEnv) fetch(work string, refspecs ...string) {
	x.t.Helper()
	runTestGit(x.t, x.path(), append([]string{"fetch", work}, refspecs...)...)
}

func (x *reconcileEnv) wantMerged(pr *domain.PullRequest, base, head string, method *domain.MergeMethod, mergedBy *string) {
	x.t.Helper()
	got := x.pr(pr.Number)
	if got.Status != domain.PullRequestStatusMerged || got.MergedAt == nil || got.BaseSHA != base || got.HeadSHA != head {
		x.t.Fatalf("pr #%d = status %s merged_at %v base %s head %s; want merged, base %s head %s", pr.Number, got.Status, got.MergedAt, got.BaseSHA, got.HeadSHA, base, head)
	}
	if (method == nil) != (got.MergeMethod == nil) || method != nil && *method != *got.MergeMethod {
		x.t.Errorf("pr #%d merge method = %v, want %v", pr.Number, got.MergeMethod, method)
	}
	if (mergedBy == nil) != (got.MergedBy == nil) || mergedBy != nil && *mergedBy != *got.MergedBy {
		x.t.Errorf("pr #%d merged by = %v, want %v", pr.Number, got.MergedBy, mergedBy)
	}
}

func (x *reconcileEnv) wantOpen(prs ...*domain.PullRequest) {
	x.t.Helper()
	for _, pr := range prs {
		if got := x.pr(pr.Number); got.Status != domain.PullRequestStatusOpen || got.MergedAt != nil {
			x.t.Errorf("pr #%d = %s, want open", pr.Number, got.Status)
		}
	}
}

func (x *reconcileEnv) wantEvents(want ...int64) {
	x.t.Helper()
	if got := x.events(); !slices.Equal(got, want) {
		x.t.Errorf("pull_request_merged webhooks for %v, want %v", got, want)
	}
}

func head(t *testing.T, work string) string {
	t.Helper()
	return runTestGit(t, work, "rev-parse", "HEAD")
}

// A sync that advances the target branch over the commits of open local pull
// requests marks them merged, for merge commits and fast-forwards alike.
func TestSyncUpstream_ReconcilesMergedPullRequests(t *testing.T) {
	for _, mode := range []string{"merge", "fast-forward"} {
		t.Run(mode, func(t *testing.T) {
			e := newAutoSyncEnv(t, domain.UpstreamSyncManual)
			x := newReconcileEnv(t, e.be, "app")
			base := head(t, e.seedWork)
			runTestGit(t, e.seedWork, "checkout", "-b", "feat")
			commitFile(t, e.seedWork, "feat.txt", "feat\n")
			featHead := head(t, e.seedWork)
			runTestGit(t, e.seedWork, "branch", "empty", base)
			x.fetch(e.seedWork, "feat:refs/heads/feat", "empty:refs/heads/empty")
			feat := x.openPR("feat", "main")
			empty := x.openPR("empty", "main")
			other := x.openPR("feat", "release")

			runTestGit(t, e.seedWork, "checkout", "main")
			if mode == "merge" {
				runTestGit(t, e.seedWork, "merge", "--no-ff", "-m", "Merge feat", "feat")
			} else {
				runTestGit(t, e.seedWork, "merge", "--ff-only", "feat")
			}
			runTestGit(t, e.seedWork, "push", "origin", "main")

			if _, err := e.be.SyncUpstream(x.ctx, "app", SyncOptions{DryRun: true}); err != nil {
				t.Fatal(err)
			}
			x.wantOpen(feat, empty, other)

			res, err := e.be.SyncUpstream(x.ctx, "app", SyncOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Branches) != 1 || res.Branches[0].Action != "fast_forwarded" {
				t.Fatalf("sync = %+v", res.Branches)
			}
			x.wantMerged(feat, base, featHead, nil, nil)
			x.wantOpen(empty, other)
			x.wantEvents(feat.Number)
			if x.ref("refs/heads/feat") != featHead {
				t.Error("the sync deleted the merged source branch")
			}

			// Syncing again finds nothing new.
			if _, err := e.be.SyncUpstream(x.ctx, "app", SyncOptions{}); err != nil {
				t.Fatal(err)
			}
			x.wantEvents(feat.Number)
		})
	}
}

// A push to the target branch marks open pull requests merged whose source
// branch it now contains; branch creations and deletions do not.
func TestPostReceive_ReconcilesMergedPullRequests(t *testing.T) {
	e := newAutoSyncEnv(t, domain.UpstreamSyncManual)
	x := newReconcileEnv(t, e.be, "app")
	t.Setenv("COMBINE_PUBLIC_KEY", "")
	t.Setenv("COMBINE_USERNAME", "dev")
	base := head(t, e.seedWork)
	runTestGit(t, e.seedWork, "checkout", "-b", "feat")
	commitFile(t, e.seedWork, "feat.txt", "feat\n")
	featHead := head(t, e.seedWork)
	runTestGit(t, e.seedWork, "branch", "empty", base)
	x.fetch(e.seedWork, "feat:refs/heads/feat", "empty:refs/heads/empty")
	feat := x.openPR("feat", "main")
	empty := x.openPR("empty", "main")

	runTestGit(t, e.seedWork, "checkout", "main")
	runTestGit(t, e.seedWork, "merge", "--no-ff", "-m", "Merge feat", "feat")
	newMain := head(t, e.seedWork)
	x.fetch(e.seedWork, "main:refs/heads/main")

	post := func(args ...domain.HookArg) {
		e.be.PostReceive(x.ctx, io.Discard, io.Discard, "app", args)
	}
	// Creating or deleting a branch merges nothing.
	post(domain.HookArg{RefName: "refs/heads/main", OldSha: domain.ZeroOID, NewSha: newMain},
		domain.HookArg{RefName: "refs/heads/gone", OldSha: base, NewSha: domain.ZeroOID},
		domain.HookArg{RefName: "refs/tags/v1", OldSha: base, NewSha: newMain})
	x.wantOpen(feat, empty)
	x.wantEvents()

	post(domain.HookArg{RefName: "refs/heads/main", OldSha: base, NewSha: newMain})
	x.wantMerged(feat, base, featHead, nil, &x.author.ID)
	x.wantOpen(empty)
	x.wantEvents(feat.Number)
	if x.ref("refs/heads/feat") != featHead {
		t.Error("the push deleted the merged source branch")
	}
}

// newLocalPREnv is newPREnv with a local repository org/app whose main and
// feature/a branches are those of the upstream, and the upstream pull
// request PROpen at the local head of feature/a.
func newLocalPREnv(t *testing.T, edit func(*domain.Repo)) (*prEnv, *reconcileEnv, string) {
	t.Helper()
	e := newPREnv(t, edit)
	x := newReconcileEnv(t, e.be, "org/app")
	if _, err := e.be.store.UpsertIdentity(x.ctx, bot.ActorID, bot.ActorName, "Flow bot", "agent"); err != nil {
		t.Fatal(err)
	}
	bare := repoPath(e.be, "org/app")
	if _, err := git.InitWithRefFormat(x.ctx, bare, true, domain.RefFormatFiles); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")
	runTestGit(t, filepath.Dir(work), "init", "-b", "main", work)
	commitFile(t, work, "README.md", "v1\n")
	runTestGit(t, work, "checkout", "-b", "feature/a")
	commitFile(t, work, "a.txt", "a\n")
	x.fetch(work, "main:refs/heads/main", "feature/a:refs/heads/feature/a")
	runTestGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	setPRHead(e, forgetest.PROpen, x.ref("refs/heads/feature/a"), nil)
	return e, x, work
}

// setPRHead puts upstream pull request n at head, editing it further if set.
func setPRHead(e *prEnv, n int, head string, edit func(*domain.ForgePR)) {
	for _, pr := range forgetest.FixturePRs(prRef) {
		if pr.Number == forgetest.PROpen {
			pr.Number, pr.HeadSHA = n, head
			if edit != nil {
				edit(&pr)
			}
			e.f.PutPR(prRef, pr)
			return
		}
	}
}

// Merging an upstream pull request through Combine marks the local pull
// request of the same branches merged, whatever the merge method, when the
// local source branch is at the merged head.
func TestForgePRMerge_ReconcilesLocalPullRequest(t *testing.T) {
	allowAll := func(r *domain.Repo) { r.AllowMergeCommit, r.AllowSquashMerge, r.AllowRebaseMerge = true, true, true }
	for _, method := range []domain.MergeMethod{domain.MergeMethodMerge, domain.MergeMethodSquash, domain.MergeMethodRebase} {
		t.Run(string(method), func(t *testing.T) {
			e, x, _ := newLocalPREnv(t, allowAll)
			featHead, mainHead := x.ref("refs/heads/feature/a"), x.ref("refs/heads/main")
			pr := x.openPR("feature/a", "main")
			other := x.openPR("feature/a", "release")
			out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, MergeMethod: method}, bot, e.allow("pr:merge"))
			if err != nil || !out.Merged {
				t.Fatalf("merge = %+v, %v", out, err)
			}
			if !slices.Equal(out.LocalPullRequestsMerged, []int64{pr.Number}) || out.LocalBranchDeleted {
				t.Errorf("merge = %+v", out)
			}
			m := method
			x.wantMerged(pr, mainHead, featHead, &m, &bot.ActorID)
			x.wantOpen(other)
			x.wantEvents(pr.Number)
			if x.ref("refs/heads/feature/a") != featHead {
				t.Error("deleted the local branch without delete_branch")
			}

			// A retry, and the ancestry check of a later sync, change nothing.
			again, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead}, bot, e.allow("pr:merge"))
			if err != nil || !again.AlreadyMerged || len(again.LocalPullRequestsMerged) != 0 {
				t.Errorf("retry = %+v, %v", again, err)
			}
			x.be.ReconcileMergedPullRequestsByAncestry(x.ctx, x.domainRepo(), "main", mainHead, featHead, nil)
			x.wantEvents(pr.Number)
			x.wantMerged(pr, mainHead, featHead, &m, &bot.ActorID)
		})
	}
}

// A local branch that moved past the merged head, or an upstream pull
// request from a fork, leaves the local pull request open.
func TestForgePRMerge_SkipsUnsafeReconciliation(t *testing.T) {
	t.Run("BranchMoved", func(t *testing.T) {
		e, x, work := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		pr := x.openPR("feature/a", "main")
		commitFile(t, work, "b.txt", "unmerged\n")
		x.fetch(work, "+feature/a:refs/heads/feature/a")
		moved := x.ref("refs/heads/feature/a")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || !out.BranchDeleted || out.LocalBranchDeleted || len(out.LocalPullRequestsMerged) != 0 {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		x.wantOpen(pr)
		x.wantEvents()
		if x.ref("refs/heads/feature/a") != moved {
			t.Error("deleted a local branch with unmerged commits")
		}
	})

	t.Run("Fork", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		setPRHead(e, 7, featHead, func(p *domain.ForgePR) { p.HeadRepo = "mallory/app" })
		pr := x.openPR("feature/a", "main")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", 7, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || out.LocalBranchDeleted || len(out.LocalPullRequestsMerged) != 0 {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		x.wantOpen(pr)
		x.wantEvents()
		if x.ref("refs/heads/feature/a") != featHead {
			t.Error("deleted the local branch of a fork's pull request")
		}
	})
}

// delete_branch also deletes the local source branch, but only a
// same-repository one that is at the merged head and is no base branch.
func TestForgePRMerge_DeletesLocalBranch(t *testing.T) {
	t.Run("Deleted", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		pr := x.openPR("feature/a", "main")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || !out.BranchDeleted || !out.LocalBranchDeleted {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		x.wantEvents(pr.Number)
		if x.ref("refs/heads/feature/a") != "" {
			t.Error("the local branch is still there")
		}
		// The diff of the merged pull request outlives its branch.
		if got := x.pr(pr.Number); got.HeadSHA != featHead {
			t.Errorf("head = %s", got.HeadSHA)
		}
	})

	t.Run("NoLocalPullRequest", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.LocalBranchDeleted || x.ref("refs/heads/feature/a") != "" {
			t.Fatalf("merge = %+v, %v", out, err)
		}
	})

	t.Run("Missing", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		runTestGit(t, x.path(), "update-ref", "-d", "refs/heads/feature/a")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || !out.BranchDeleted || out.LocalBranchDeleted {
			t.Fatalf("merge = %+v, %v", out, err)
		}
	})

	t.Run("DefaultBranch", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		mainHead := x.ref("refs/heads/main")
		setPRHead(e, 8, mainHead, func(p *domain.ForgePR) { p.SourceBranch, p.TargetBranch = "main", "release" })
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", 8, ForgePRMergeInput{HeadSHA: mainHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || out.BranchDeleted || out.LocalBranchDeleted {
			t.Fatalf("merge = %+v, %v", out, err)
		}
		if x.ref("refs/heads/main") != mainHead {
			t.Error("deleted the default branch")
		}
	})

	t.Run("OtherOpenPullRequest", func(t *testing.T) {
		e, x, _ := newLocalPREnv(t, nil)
		featHead := x.ref("refs/heads/feature/a")
		x.openPR("feature/a", "release")
		out, err := e.be.MergeForgePullRequest(x.ctx, "org/app", forgetest.PROpen, ForgePRMergeInput{HeadSHA: featHead, DeleteBranch: true}, bot, e.allow("pr:merge"))
		if err != nil || !out.Merged || out.LocalBranchDeleted || x.ref("refs/heads/feature/a") != featHead {
			t.Fatalf("merge = %+v, %v", out, err)
		}
	})
}

// initPollRepo makes the poll environment's repository a Git repository with
// master and feat, returning the head of feat.
func initPollRepo(t *testing.T, e *pollEnv, x *reconcileEnv) (work string) {
	t.Helper()
	bare := repoPath(e.be, "combine")
	if err := os.RemoveAll(bare); err != nil {
		t.Fatal(err)
	}
	if _, err := git.InitWithRefFormat(x.ctx, bare, true, domain.RefFormatFiles); err != nil {
		t.Fatal(err)
	}
	work = filepath.Join(t.TempDir(), "work")
	runTestGit(t, filepath.Dir(work), "init", "-b", "master", work)
	commitFile(t, work, "README.md", "v1\n")
	runTestGit(t, work, "checkout", "-b", "feat")
	commitFile(t, work, "feat.txt", "feat\n")
	x.fetch(work, "master:refs/heads/master", "feat:refs/heads/feat")
	return work
}

// The poller marks the local pull request of an upstream pull request it sees
// being merged, by any method, merged when the local branch is at its head.
func TestUpstreamPoller_ReconcilesMergedPullRequests(t *testing.T) {
	// poll is e.step with a context that carries the configuration webhooks
	// need.
	poll := func(e *pollEnv, x *reconcileEnv, fn func(), want ...string) {
		t.Helper()
		e.g.update(fn)
		if err := e.poller.PollRepo(x.ctx, e.repo(), 30); err != nil {
			t.Fatalf("poll: %v", err)
		}
		e.want(e.unread(), want...)
	}
	merge := func(e *pollEnv, pr obj) func() {
		return func() {
			pr["state"], pr["closed_at"], pr["merged_at"], pr["updated_at"] = "closed", e.g.ts(0), e.g.ts(0), e.g.ts(0)
			pr["merge_commit_sha"] = "squashed"
		}
	}
	for _, tc := range []struct {
		name   string
		moved  bool
		fork   bool
		merged bool
	}{{"Merged", false, false, true}, {"BranchMoved", true, false, false}, {"Fork", false, true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			eachStore(t, func(t *testing.T, st domain.Store) {
				e := newPollEnv(t, st)
				x := newReconcileEnv(t, e.be, "combine")
				work := initPollRepo(t, e, x)
				featHead, masterHead := x.ref("refs/heads/feat"), x.ref("refs/heads/master")
				local := x.openPR("feat", "master")
				if tc.moved {
					commitFile(t, work, "more.txt", "unmerged\n")
					x.fetch(work, "+feat:refs/heads/feat")
				}
				localHead := x.ref("refs/heads/feat")
				poll(e, x, nil)
				var pr obj
				poll(e, x, func() {
					pr = e.g.pull(7, featHead, 0)
					if tc.fork {
						pr["head"].(obj)["repo"] = obj{"full_name": "mallory/Combine"}
					}
				}, "pull_request.opened #7")
				x.wantOpen(local)
				poll(e, x, merge(e, pr), "pull_request.merged #7")
				if tc.merged {
					x.wantMerged(local, masterHead, featHead, nil, nil)
					x.wantEvents(local.Number)
				} else {
					x.wantOpen(local)
					x.wantEvents()
				}
				if x.ref("refs/heads/feat") != localHead {
					t.Error("the poller changed the source branch")
				}
			})
		})
	}
}

// Pull requests merged before the first poll are history: the backfill never
// reconciles them.
func TestUpstreamPoller_BackfillDoesNotReconcile(t *testing.T) {
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := newPollEnv(t, st)
	now := time.Now()
	pr := &domain.ForgeEventPR{Number: 7, MergedAt: &now, SourceBranch: "feat", HeadSHA: "abc", HeadRepo: fakeRepo, TargetBranch: "master"}
	for _, first := range []bool{true, false} {
		rp := &repoPoll{p: e.poller, repo: e.repo(), source: domain.ForgeProviderGitHub, full: fakeRepo, forge: e.reader(), first: first}
		if err := rp.pullClosed(t.Context(), pr, func(string, int64, string, string, string) {}); err != nil {
			t.Fatal(err)
		}
		if want := !first; (len(rp.merged) == 1) != want {
			t.Errorf("first=%v: merged %+v", first, rp.merged)
		}
		if !first && (rp.merged[0].Fork || rp.merged[0].HeadSHA != "abc" || !strings.EqualFold(rp.merged[0].TargetBranch, "master")) {
			t.Errorf("merged = %+v", rp.merged[0])
		}
	}
}
