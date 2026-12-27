package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

func commitFile(t *testing.T, work, name, content, msg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	runGitTestCmd(t, work, "add", name)
	runGitTestCmd(t, work, "commit", "-m", msg)
}

func TestRebaseBranches_ReplaysCommitsOntoDivergedBase(t *testing.T) {
	for _, rf := range []string{domain.RefFormatReftable, domain.RefFormatFiles} {
		t.Run(rf, func(t *testing.T) {
			bare := filepath.Join(t.TempDir(), "rebase-"+rf+".git")
			seedBareRepoWithCommit(t, bare, rf)

			work := filepath.Join(t.TempDir(), "work")
			runGitTestCmd(t, filepath.Dir(work), "clone", bare, work)
			runGitTestCmd(t, work, "checkout", "-b", "feat/rebase")
			commitFile(t, work, "a.txt", "a\n", "feat: add a")
			commitFile(t, work, "b.txt", "b\n", "fix: add b\n\nBody line.")
			runGitTestCmd(t, work, "push", "origin", "feat/rebase")

			// Diverge main so a fast-forward is impossible.
			runGitTestCmd(t, work, "checkout", "main")
			commitFile(t, work, "main.txt", "main\n", "chore: main moves")
			runGitTestCmd(t, work, "push", "origin", "main")
			oldMain := runGitTestCmd(t, work, "rev-parse", "main")

			r, err := Open(bare)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			res, err := r.RebaseBranches(t.Context(), "main", "feat/rebase", "")
			if err != nil {
				t.Fatalf("RebaseBranches: %v", err)
			}

			gotMain, err := r.ShowRefVerify("refs/heads/main")
			if err != nil {
				t.Fatalf("ShowRefVerify: %v", err)
			}
			if gotMain != res.MergeCommit {
				t.Fatalf("main=%s, want %s", gotMain, res.MergeCommit)
			}

			// Linear history: two replayed single-parent commits on top of old main.
			log := runGitTestCmd(t, bare, "log", "--format=%P|%s|%an", oldMain+"..main")
			lines := strings.Split(log, "\n")
			if len(lines) != 2 {
				t.Fatalf("expected 2 replayed commits, got %d:\n%s", len(lines), log)
			}
			for _, l := range lines {
				parts := strings.Split(l, "|")
				if len(strings.Fields(parts[0])) != 1 {
					t.Fatalf("expected single-parent commit, got %q", l)
				}
				if parts[2] != "Tester" {
					t.Fatalf("author not preserved: %q", l)
				}
			}
			if !strings.Contains(lines[0], "|fix: add b|") || !strings.Contains(lines[1], "|feat: add a|") {
				t.Fatalf("commit messages not preserved in order:\n%s", log)
			}
			body := runGitTestCmd(t, bare, "show", "-s", "--format=%B", "main")
			if !strings.Contains(body, "Body line.") {
				t.Fatalf("commit body not preserved: %q", body)
			}
			if p := runGitTestCmd(t, bare, "rev-parse", "main~2"); p != oldMain {
				t.Fatalf("main~2=%s, want old main %s", p, oldMain)
			}
			// Squash would have produced one commit; ensure files from both are present.
			for _, f := range []string{"a.txt", "b.txt", "main.txt"} {
				runGitTestCmd(t, bare, "cat-file", "-e", "main:"+f)
			}
		})
	}
}

func TestRebaseBranches_FastForwardKeepsHashes(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "rebase-ff.git")
	seedBareBranch(t, bare, domain.RefFormatReftable)

	r, err := Open(bare)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	head, err := r.ShowRefVerify("refs/heads/feat/one")
	if err != nil {
		t.Fatalf("ShowRefVerify feat: %v", err)
	}
	res, err := r.RebaseBranches(t.Context(), "main", "feat/one", "")
	if err != nil {
		t.Fatalf("RebaseBranches: %v", err)
	}
	if res.MergeCommit != head {
		t.Fatalf("fast-forward rebase produced %s, want branch head %s", res.MergeCommit, head)
	}
	if got, _ := r.ShowRefVerify("refs/heads/main"); got != head {
		t.Fatalf("main=%s, want %s", got, head)
	}
}

func TestRebaseBranches_ConflictLeavesBaseUntouched(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "rebase-conflict.git")
	seedBareRepoWithCommit(t, bare, domain.RefFormatReftable)

	work := filepath.Join(t.TempDir(), "work")
	runGitTestCmd(t, filepath.Dir(work), "clone", bare, work)
	runGitTestCmd(t, work, "checkout", "-b", "feat/conflict")
	commitFile(t, work, "README.md", "feature\n", "feat: change readme")
	runGitTestCmd(t, work, "push", "origin", "feat/conflict")
	runGitTestCmd(t, work, "checkout", "main")
	commitFile(t, work, "README.md", "main\n", "chore: change readme")
	runGitTestCmd(t, work, "push", "origin", "main")
	oldMain := runGitTestCmd(t, work, "rev-parse", "main")

	r, err := Open(bare)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := r.RebaseBranches(t.Context(), "main", "feat/conflict", ""); err == nil {
		t.Fatal("expected conflict error")
	}
	if got, _ := r.ShowRefVerify("refs/heads/main"); got != oldMain {
		t.Fatalf("main moved to %s after failed rebase, want %s", got, oldMain)
	}
}
