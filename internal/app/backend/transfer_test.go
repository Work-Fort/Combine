package backend

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
	"github.com/Work-Fort/Combine/tests/teststore"
)

func TestTransferBranches(t *testing.T) {
	dir := t.TempDir()
	be := New(t.Context(), teststore.Open(t), BackendConfig{Ports: testports.New(dir), GitRefFormat: domain.RefFormatFiles}, log.New(io.Discard))
	repo, err := be.CreateRepository(t.Context(), "app", nil, domain.RepoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	check := func(when, branch string, base, protected bool) {
		t.Helper()
		if got, err := be.ApprovedTransferBase(t.Context(), repo, branch); err != nil || got != base {
			t.Errorf("%s: base %s = %v, %v", when, branch, got, err)
		}
		if got, err := be.ProtectedBranch(t.Context(), repo, branch); err != nil || got != protected {
			t.Errorf("%s: protected %s = %v, %v", when, branch, got, err)
		}
	}
	check("empty", "topic", false, true)

	work := t.TempDir()
	runTestGit(t, work, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, work, "add", ".")
	runTestGit(t, work, "commit", "-m", "c")
	runTestGit(t, work, "push", filepath.Join(dir, "repos", "app.git"), "main", "main:topic")
	runTestGit(t, filepath.Join(dir, "repos", "app.git"), "symbolic-ref", "HEAD", "refs/heads/main") // as after a push over HTTP
	check("plain", "main", true, true)
	check("plain", "topic", false, false)
	check("plain", "release/1", false, false)

	for revision, settings := range []string{
		`{"branch_rules":[{"name":"r","targets":["release/*"],"block_deletion":true}]}`,
		`{"branch_rules":[{"name":"all","targets":["` + domain.ForgeTargetAllBranches + `"],"require_pull_request":true}]}`,
	} {
		if err := be.store.CreateForgeDesiredRevision(t.Context(), &domain.ForgeDesiredRevision{RepoID: repo.ID, Revision: int64(revision + 1), SettingsJSON: settings, CreatedBy: "t"}); err != nil {
			t.Fatal(err)
		}
		check("rule", "release/1", false, true)
		check("rule", "topic", false, revision == 1)
	}
	mirror := *repo
	mirror.Mirror = true
	if got, err := be.ProtectedBranch(t.Context(), &mirror, "x"); err != nil || !got {
		t.Errorf("mirror: %v, %v", got, err)
	}
}
