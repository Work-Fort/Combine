package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func seedBareBranch(t *testing.T, barePath, refFormat string) {
	t.Helper()
	seedBareRepoWithCommit(t, barePath, refFormat)

	// Push an independent feature branch cleanly mergeable into main.
	work := filepath.Join(t.TempDir(), "feat")
	runGitTestCmd(t, filepath.Dir(work), "clone", barePath, work)
	runGitTestCmd(t, work, "checkout", "-b", "feat/one")
	if err := os.WriteFile(filepath.Join(work, "feat.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatalf("write feat.txt: %v", err)
	}
	runGitTestCmd(t, work, "add", "feat.txt")
	runGitTestCmd(t, work, "commit", "-m", "add feat")
	runGitTestCmd(t, work, "push", "origin", "feat/one")
}

func TestMergeAndSquashBranches_Reftable(t *testing.T) {
	bare := filepath.Join(t.TempDir(), "merge-reftable.git")
	seedBareBranch(t, bare, RefFormatReftable)

	r, err := Open(bare)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	res, err := r.MergeBranches(t.Context(), "main", "feat/one", "merge feat/one")
	if err != nil {
		t.Fatalf("MergeBranches: %v", err)
	}
	gotMain, err := r.ShowRefVerify("refs/heads/main")
	if err != nil {
		t.Fatalf("ShowRefVerify main: %v", err)
	}
	if gotMain != res.MergeCommit {
		t.Fatalf("main=%s, want %s", gotMain, res.MergeCommit)
	}

	// Push another branch and verify SquashBranches also advances main atomically.
	work2 := filepath.Join(t.TempDir(), "feat2")
	runGitTestCmd(t, filepath.Dir(work2), "clone", bare, work2)
	runGitTestCmd(t, work2, "checkout", "-b", "feat/two")
	if err := os.WriteFile(filepath.Join(work2, "feat2.txt"), []byte("squash\n"), 0o644); err != nil {
		t.Fatalf("write feat2.txt: %v", err)
	}
	runGitTestCmd(t, work2, "add", "feat2.txt")
	runGitTestCmd(t, work2, "commit", "-m", "add feat2")
	runGitTestCmd(t, work2, "push", "origin", "feat/two")

	sqRes, err := r.SquashBranches(t.Context(), "main", "feat/two", "squash feat/two")
	if err != nil {
		t.Fatalf("SquashBranches: %v", err)
	}
	gotAfterSq, err := r.ShowRefVerify("refs/heads/main")
	if err != nil {
		t.Fatalf("ShowRefVerify after squash: %v", err)
	}
	if gotAfterSq != sqRes.MergeCommit {
		t.Fatalf("main=%s, want %s", gotAfterSq, sqRes.MergeCommit)
	}
}

func TestUpdateRefCAS_ConflictDetection(t *testing.T) {
	for _, rf := range []string{RefFormatReftable, RefFormatFiles} {
		t.Run(rf, func(t *testing.T) {
			bare := filepath.Join(t.TempDir(), "cas-"+rf+".git")
			seedBareBranch(t, bare, rf)

			r, err := Open(bare)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}

			staleOld, err := r.ShowRefVerify("refs/heads/main")
			if err != nil {
				t.Fatalf("ShowRefVerify stale: %v", err)
			}

			// First concurrent merge advances main.
			winRes, err := r.MergeBranches(t.Context(), "main", "feat/one", "winner merge")
			if err != nil {
				t.Fatalf("winner MergeBranches: %v", err)
			}

			// Simulate a second merger attempting CAS with the stale baseHash.
			featHead, err := r.ShowRefVerify("refs/heads/feat/one")
			if err != nil {
				t.Fatalf("ShowRefVerify feat/one: %v", err)
			}
			err = r.UpdateRefCAS(t.Context(), "refs/heads/main", featHead, staleOld)
			if !errors.Is(err, ErrRefConflict) {
				t.Fatalf("expected ErrRefConflict, got %v", err)
			}

			// Confirm the winning commit was not overwritten.
			currentMain, err := r.ShowRefVerify("refs/heads/main")
			if err != nil {
				t.Fatalf("ShowRefVerify after conflict: %v", err)
			}
			if currentMain != winRes.MergeCommit {
				t.Fatalf("main was overwritten: got %s, want %s", currentMain, winRes.MergeCommit)
			}
		})
	}
}
