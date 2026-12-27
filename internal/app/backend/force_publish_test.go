package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

const forceRepo = "force-test"

// forceFixture is an upstream with main, trunk-2 and feat, imported into
// Combine, where every one of them has since been rewritten.
type forceFixture struct {
	t        *testing.T
	be       *Backend
	store    domain.Store
	upstream string
	old      string // commit all upstream branches are at
	rewrite  string // commit all Combine branches are at

	// The upstream's server goroutines use these while the test runs.
	mu        sync.Mutex
	requests  int               // served since beforeRequest
	onRequest func(request int) // runs before each request, counted from 1
}

// beforeRequest runs fn before the nth request the upstream serves from now on.
func (f *forceFixture) beforeRequest(n int, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = 0
	f.onRequest = func(request int) {
		if request == n {
			fn()
		}
	}
}

func (f *forceFixture) countRequest() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if f.onRequest != nil {
		f.onRequest(f.requests)
	}
}

func newForceFixture(t *testing.T) *forceFixture {
	t.Helper()
	ctx := t.Context()
	f := &forceFixture{t: t, upstream: filepath.Join(t.TempDir(), "upstream.git")}
	if _, err := git.InitWithRefFormat(ctx, f.upstream, true, domain.RefFormatFiles); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")
	runTestGit(t, filepath.Dir(work), "init", "-b", "main", work)
	runTestGit(t, work, "commit", "--allow-empty", "-m", "base")
	runTestGit(t, work, "commit", "--allow-empty", "-m", "original")
	f.old = runTestGit(t, work, "rev-parse", "HEAD")
	for _, b := range []string{"main", "trunk-2", "feat"} {
		runTestGit(t, work, "push", f.upstream, "HEAD:refs/heads/"+b)
	}
	runTestGit(t, f.upstream, "symbolic-ref", "HEAD", "refs/heads/main")

	url, caFile, _ := startTLSGitUpstream(t, f.upstream, func() string {
		f.countRequest()
		return ""
	})
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.store = st
	dp := t.TempDir()
	f.be = New(ctx, st, BackendConfig{
		Ports:                testports.New(dp),
		DataDir:              dp,
		GitRefFormat:         domain.RefFormatReftable,
		UpstreamAllowedHosts: []string{"127.0.0.1"},
		UpstreamAllowPrivate: true,
		UpstreamCACert:       caFile,
	}, log.Default())
	repo, _, err := f.be.ImportUpstreamRepository(ctx, forceRepo, nil, ImportUpstreamRequest{
		Name: forceRepo, UpstreamURL: url, PublicBranches: []string{"main", "trunk-*"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if repo.UpstreamAllowTrunkForcePush {
		t.Fatal("trunk force-push must be off by default")
	}

	runTestGit(t, work, "commit", "--amend", "--allow-empty", "-m", "rewritten")
	f.rewrite = runTestGit(t, work, "rev-parse", "HEAD")
	r, err := f.be.OpenRepo(forceRepo)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"main", "trunk-2", "feat"} {
		runTestGit(t, work, "push", "--force", repoDir(r), "HEAD:refs/heads/"+b)
	}
	return f
}

func (f *forceFixture) settings(trunkPush, trunkForcePush bool) {
	f.t.Helper()
	if _, err := f.be.UpdateRepoUpstream(f.t.Context(), forceRepo, UpdateUpstreamRequest{
		AllowTrunkPush: &trunkPush, AllowTrunkForcePush: &trunkForcePush,
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *forceFixture) publish(branch, as, lease string, admin bool) error {
	f.t.Helper()
	_, err := f.be.PublishBranch(f.t.Context(), forceRepo, PublishBranchOptions{
		Branch: branch, UpstreamBranch: as, ForceWithLease: &lease, CallerIsAdmin: admin,
		Caller: &domain.Identity{ID: "id-alice", Username: "alice"},
	})
	return err
}

func (f *forceFixture) wantUpstream(branch, want string) {
	f.t.Helper()
	if got := runTestGit(f.t, f.upstream, "rev-parse", "refs/heads/"+branch); got != want {
		f.t.Errorf("upstream %s is at %s, want %s", branch, got, want)
	}
}

func (f *forceFixture) audit() []*domain.ForcePublish {
	f.t.Helper()
	recs, err := f.store.ListForcePublishes(f.t.Context(), forceRepo)
	if err != nil {
		f.t.Fatal(err)
	}
	return recs
}

func TestForcePublish_RewrittenFeatureBranch(t *testing.T) {
	f := newForceFixture(t)

	_, err := f.be.PublishBranch(t.Context(), forceRepo, PublishBranchOptions{Branch: "feat", CallerIsAdmin: true})
	if !errors.Is(err, ErrUpstreamConflict) || !strings.Contains(err.Error(), "force_with_lease") {
		t.Fatalf("publish without a lease = %v, want a conflict that mentions force_with_lease", err)
	}
	f.wantUpstream("feat", f.old)
	if n := len(f.audit()); n != 0 {
		t.Fatalf("plain publish left %d audit records", n)
	}

	if err := f.publish("feat", "", f.old, false); err != nil {
		t.Fatalf("publish with the correct lease: %v", err)
	}
	f.wantUpstream("feat", f.rewrite)
	recs := f.audit()
	if len(recs) != 1 {
		t.Fatalf("got %d audit records, want 1", len(recs))
	}
	if r := recs[0]; r.ActorID != "id-alice" || r.ActorName != "alice" || r.Repo != forceRepo || r.UpstreamURL == "" ||
		r.Branch != "feat" || r.UpstreamBranch != "feat" || r.OldSHA != f.old || r.NewSHA != f.rewrite ||
		r.Result != domain.ForcePublishPushed || r.StartedAt.IsZero() || r.FinishedAt.IsZero() {
		t.Errorf("audit record = %+v", r)
	}

	// The audit trail outlives the repository.
	if err := f.store.DeleteRepoByName(t.Context(), forceRepo); err != nil {
		t.Fatal(err)
	}
	if n := len(f.audit()); n != 1 {
		t.Errorf("%d audit records after deleting the repository, want 1", n)
	}
}

func TestForcePublish_InvalidOrStaleLease(t *testing.T) {
	f := newForceFixture(t)
	for _, lease := range []string{
		"", " ", "*", "feat", "refs/heads/feat", f.old[:12], f.old[:39], f.old + "0", " " + f.old,
		strings.Repeat("0", 40), strings.Repeat("g", 40), strings.Repeat("a", 64),
	} {
		if err := f.publish("feat", "", lease, true); !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("lease %q = %v, want ErrUpstreamValidation", lease, err)
		}
	}
	for _, lease := range []string{f.rewrite, strings.Repeat("a", 40)} {
		if err := f.publish("feat", "", lease, true); !errors.Is(err, ErrUpstreamConflict) {
			t.Errorf("stale lease %s = %v, want ErrUpstreamConflict", lease, err)
		}
	}
	if err := f.publish("feat", "new-branch", f.old, true); !errors.Is(err, ErrUpstreamConflict) {
		t.Errorf("lease on a missing branch = %v, want ErrUpstreamConflict", err)
	}
	f.wantUpstream("feat", f.old)

	lease := f.rewrite
	if _, err := f.be.PublishBranch(t.Context(), forceRepo, PublishBranchOptions{Branch: "feat", ForceWithLease: &lease, DryRun: true}); !errors.Is(err, ErrUpstreamConflict) {
		t.Errorf("dry run with a stale lease = %v, want ErrUpstreamConflict", err)
	}
	lease = f.old
	if res, err := f.be.PublishBranch(t.Context(), forceRepo, PublishBranchOptions{Branch: "feat", ForceWithLease: &lease, DryRun: true}); err != nil || res.Pushed {
		t.Errorf("dry run = %+v, %v", res, err)
	}
	f.wantUpstream("feat", f.old)
	if n := len(f.audit()); n != 0 {
		t.Errorf("refused and dry-run publishes left %d audit records", n)
	}
}

// The upstream moves after Combine looked at it but before the push, so only
// the lease on the push itself can catch it.
func TestForcePublish_UpstreamMovesDuringPublish(t *testing.T) {
	f := newForceFixture(t)
	moved := runTestGit(t, f.upstream, "rev-parse", f.old+"~1")
	f.beforeRequest(2, func() {
		runTestGit(t, f.upstream, "update-ref", "refs/heads/feat", moved)
	})
	if err := f.publish("feat", "", f.old, true); !errors.Is(err, ErrUpstreamConflict) {
		t.Fatalf("publish = %v, want ErrUpstreamConflict", err)
	}
	f.wantUpstream("feat", moved)
	if recs := f.audit(); len(recs) != 1 || recs[0].Result != domain.ForcePublishRejected {
		t.Errorf("audit records = %+v, want one rejected", recs)
	}
}

func TestForcePublish_Trunk(t *testing.T) {
	f := newForceFixture(t)
	targets := []struct{ branch, as string }{{"main", ""}, {"feat", "main"}, {"feat", "refs/heads/main"}, {"trunk-2", ""}, {"feat", "master"}}
	for _, c := range []struct{ push, force, admin bool }{
		{false, false, true},
		{true, false, true},
		{false, true, true},
		{true, true, false},
	} {
		f.settings(c.push, c.force)
		for _, target := range targets {
			if err := f.publish(target.branch, target.as, f.old, c.admin); !errors.Is(err, ErrTrunkProtected) {
				t.Errorf("%+v %+v = %v, want ErrTrunkProtected", c, target, err)
			}
		}
	}

	f.settings(true, true)
	if err := f.publish("main", "", f.rewrite, true); !errors.Is(err, ErrUpstreamConflict) {
		t.Errorf("stale lease on trunk = %v, want ErrUpstreamConflict", err)
	}
	if err := f.publish("main", "", "", true); !errors.Is(err, ErrUpstreamValidation) {
		t.Errorf("empty lease on trunk = %v, want ErrUpstreamValidation", err)
	}
	if _, err := f.be.PublishBranch(t.Context(), forceRepo, PublishBranchOptions{Branch: "main", CallerIsAdmin: true}); !errors.Is(err, ErrUpstreamConflict) {
		t.Errorf("trunk publish without a lease = %v, want ErrUpstreamConflict", err)
	}
	f.wantUpstream("main", f.old)
	f.wantUpstream("trunk-2", f.old)

	if err := f.publish("main", "", f.old, true); err != nil {
		t.Errorf("allowed trunk force-publish: %v", err)
	}
	if err := f.publish("feat", "trunk-2", f.old, true); err != nil {
		t.Errorf("allowed trunk force-publish with another source branch: %v", err)
	}
	f.wantUpstream("main", f.rewrite)
	f.wantUpstream("trunk-2", f.rewrite)
}

// The upstream's default branch is trunk even if Combine does not list it.
func TestForcePublish_UpstreamDefaultBranch(t *testing.T) {
	f := newForceFixture(t)
	runTestGit(t, f.upstream, "symbolic-ref", "HEAD", "refs/heads/feat")
	f.settings(true, false)
	if err := f.publish("feat", "", f.old, true); !errors.Is(err, ErrTrunkProtected) {
		t.Errorf("force-publish to the upstream default branch = %v, want ErrTrunkProtected", err)
	}
	// Without a symbolic HEAD, the default branch is unknown.
	if err := os.WriteFile(filepath.Join(f.upstream, "HEAD"), []byte(f.old+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := f.publish("feat", "", f.old, true); !errors.Is(err, ErrTrunkProtected) {
		t.Errorf("force-publish with an unknown default branch = %v, want ErrTrunkProtected", err)
	}
	f.wantUpstream("feat", f.old)
}

type noAuditStore struct{ domain.Store }

func (noAuditStore) CreateForcePublish(_ context.Context, _ *domain.ForcePublish) error {
	return errors.New("disk full")
}

func TestForcePublish_RefusedWithoutAudit(t *testing.T) {
	f := newForceFixture(t)
	f.be.store = noAuditStore{f.store}
	if err := f.publish("feat", "", f.old, true); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("publish = %v, want an audit error", err)
	}
	f.wantUpstream("feat", f.old)
}
