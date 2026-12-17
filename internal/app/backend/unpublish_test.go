package backend

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func (f *forceFixture) unpublish(branch, expected string, dryRun bool) (*UnpublishResult, error) {
	f.t.Helper()
	return f.be.UnpublishBranch(f.t.Context(), forceRepo, UnpublishBranchOptions{
		UpstreamBranch: branch, ExpectedSHA: &expected, DryRun: dryRun,
		Caller: &domain.Identity{ID: "id-alice", Username: "alice"},
	})
}

func (f *forceFixture) wantUpstreamGone(branch string) {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = f.upstream
	if out, err := cmd.Output(); err == nil {
		f.t.Errorf("upstream %s still exists at %s", branch, strings.TrimSpace(string(out)))
	}
}

// wantLocal checks that the branch in Combine is still at the rewritten commit.
func (f *forceFixture) wantLocal(branch string) {
	f.t.Helper()
	r, err := f.be.OpenRepo(forceRepo)
	if err != nil {
		f.t.Fatal(err)
	}
	if got, err := r.ShowRefVerify("refs/heads/" + branch); err != nil || got != f.rewrite {
		f.t.Errorf("Combine branch %s = %s, %v; want it unchanged at %s", branch, got, err, f.rewrite)
	}
}

func TestUnpublish_DeletesWithCorrectSHA(t *testing.T) {
	f := newForceFixture(t)
	res, err := f.unpublish("feat", f.old, false)
	if err != nil {
		t.Fatalf("unpublish: %v", err)
	}
	if !res.Deleted || res.AlreadyGone || res.DryRun || res.Commit != f.old || res.UpstreamBranch != "feat" || res.UpstreamURL == "" {
		t.Errorf("result = %+v", res)
	}
	f.wantUpstreamGone("feat")
	f.wantLocal("feat")
	f.wantUpstream("main", f.old)

	recs := f.audit()
	if len(recs) != 1 {
		t.Fatalf("got %d audit records, want 1", len(recs))
	}
	if r := recs[0]; r.ActorID != "id-alice" || r.ActorName != "alice" || r.Repo != forceRepo || r.UpstreamURL == "" ||
		r.Branch != "" || r.UpstreamBranch != "feat" || r.OldSHA != f.old || r.NewSHA != "" ||
		r.Result != domain.ForcePublishDeleted || r.StartedAt.IsZero() || r.FinishedAt.IsZero() {
		t.Errorf("audit record = %+v", r)
	}

	// Gone now: said clearly, nothing changed, nothing recorded.
	res, err = f.unpublish("feat", f.old, false)
	if err != nil || !res.AlreadyGone || res.Deleted {
		t.Errorf("unpublish of a deleted branch = %+v, %v; want already gone", res, err)
	}
	if n := len(f.audit()); n != 1 {
		t.Errorf("%d audit records after unpublishing a missing branch, want 1", n)
	}
}

func TestUnpublish_InvalidOrStaleSHA(t *testing.T) {
	f := newForceFixture(t)
	for _, sha := range []string{
		"", " ", "feat", "HEAD", f.old[:12], f.old[:39], f.old + "0", " " + f.old, strings.ToUpper(f.old),
		strings.Repeat("0", 40), strings.Repeat("g", 40),
	} {
		if _, err := f.unpublish("feat", sha, false); !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("expected_sha %q = %v, want ErrUpstreamValidation", sha, err)
		}
	}
	if _, err := f.be.UnpublishBranch(t.Context(), forceRepo, UnpublishBranchOptions{UpstreamBranch: "feat"}); !errors.Is(err, ErrUpstreamValidation) {
		t.Errorf("missing expected_sha = %v, want ErrUpstreamValidation", err)
	}
	for _, sha := range []string{f.rewrite, strings.Repeat("a", 40), strings.Repeat("a", 64)} {
		if _, err := f.unpublish("feat", sha, false); !errors.Is(err, ErrUpstreamConflict) {
			t.Errorf("stale expected_sha %s = %v, want ErrUpstreamConflict", sha, err)
		}
	}
	if _, err := f.unpublish("feat", f.rewrite, true); !errors.Is(err, ErrUpstreamConflict) {
		t.Errorf("dry run with a stale SHA = %v, want ErrUpstreamConflict", err)
	}
	f.wantUpstream("feat", f.old)
	if n := len(f.audit()); n != 0 {
		t.Errorf("refused unpublishes left %d audit records", n)
	}
}

func TestUnpublish_DryRun(t *testing.T) {
	f := newForceFixture(t)
	res, err := f.unpublish("feat", f.old, true)
	if err != nil || !res.DryRun || res.Deleted || res.AlreadyGone || res.Commit != f.old {
		t.Fatalf("dry run = %+v, %v", res, err)
	}
	f.wantUpstream("feat", f.old)
	if n := len(f.audit()); n != 0 {
		t.Errorf("dry run left %d audit records", n)
	}
	res, err = f.unpublish("missing", f.old, true)
	if err != nil || !res.AlreadyGone || res.Deleted {
		t.Errorf("dry run of a missing branch = %+v, %v; want already gone", res, err)
	}
}

// Trunk is refused for admins, whatever the settings.
func TestUnpublish_Trunk(t *testing.T) {
	f := newForceFixture(t)
	runTestGit(t, f.upstream, "branch", "master", f.old)
	for _, c := range []struct{ push, force bool }{{false, false}, {true, false}, {true, true}} {
		f.settings(c.push, c.force)
		for _, target := range []string{"main", "refs/heads/main", "trunk-2", "master"} {
			if _, err := f.unpublish(target, f.old, false); !errors.Is(err, ErrTrunkProtected) {
				t.Errorf("%+v unpublish %s = %v, want ErrTrunkProtected", c, target, err)
			}
			if _, err := f.unpublish(target, f.old, true); !errors.Is(err, ErrTrunkProtected) {
				t.Errorf("%+v dry-run unpublish %s = %v, want ErrTrunkProtected", c, target, err)
			}
		}
	}
	f.wantUpstream("main", f.old)
	f.wantUpstream("trunk-2", f.old)
	f.wantUpstream("master", f.old)

	// The upstream's default branch, and any branch if it is unknown.
	runTestGit(t, f.upstream, "symbolic-ref", "HEAD", "refs/heads/feat")
	if _, err := f.unpublish("feat", f.old, false); !errors.Is(err, ErrTrunkProtected) {
		t.Errorf("unpublish the upstream default branch = %v, want ErrTrunkProtected", err)
	}
	if err := os.WriteFile(filepath.Join(f.upstream, "HEAD"), []byte(f.old+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.unpublish("feat", f.old, false); !errors.Is(err, ErrTrunkProtected) {
		t.Errorf("unpublish with an unknown default branch = %v, want ErrTrunkProtected", err)
	}
	f.wantUpstream("feat", f.old)
	if n := len(f.audit()); n != 0 {
		t.Errorf("refused unpublishes left %d audit records", n)
	}
}

func TestUnpublish_RefusesTagsAndBadNames(t *testing.T) {
	f := newForceFixture(t)
	runTestGit(t, f.upstream, "tag", "v1.0.0", f.old)
	for _, target := range []string{"refs/tags/v1.0.0", "refs/remotes/origin/feat", "", "*", "feat..x"} {
		if _, err := f.unpublish(target, f.old, false); !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("unpublish %q = %v, want ErrUpstreamValidation", target, err)
		}
	}
	// A branch name is a branch, even if a tag has the same name.
	if res, err := f.unpublish("v1.0.0", f.old, false); err != nil || !res.AlreadyGone {
		t.Errorf("unpublish v1.0.0 = %+v, %v; want already gone", res, err)
	}
	if got := runTestGit(t, f.upstream, "rev-parse", "refs/tags/v1.0.0"); got != f.old {
		t.Errorf("tag v1.0.0 = %s, want %s", got, f.old)
	}
}

// The upstream moves after Combine looked at it but before the push, so only
// the lease on the push itself can catch it.
func TestUnpublish_UpstreamMovesDuringUnpublish(t *testing.T) {
	f := newForceFixture(t)
	moved := runTestGit(t, f.upstream, "rev-parse", f.old+"~1")
	f.beforeRequest(2, func() {
		runTestGit(t, f.upstream, "update-ref", "refs/heads/feat", moved)
	})
	if _, err := f.unpublish("feat", f.old, false); !errors.Is(err, ErrUpstreamConflict) {
		t.Fatalf("unpublish = %v, want ErrUpstreamConflict", err)
	}
	f.wantUpstream("feat", moved)
	if recs := f.audit(); len(recs) != 1 || recs[0].Result != domain.ForcePublishRejected {
		t.Errorf("audit records = %+v, want one rejected", recs)
	}
}

func TestUnpublish_RefusedWithoutAudit(t *testing.T) {
	f := newForceFixture(t)
	f.be.store = noAuditStore{f.store}
	if _, err := f.unpublish("feat", f.old, false); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Errorf("unpublish = %v, want an audit error", err)
	}
	f.wantUpstream("feat", f.old)
}
