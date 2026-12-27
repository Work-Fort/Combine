package git

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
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
	seedBareBranch(t, bare, domain.RefFormatReftable)

	r, err := Open(bare)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	res, err := r.MergeBranches(t.Context(), "main", "feat/one", "", "merge feat/one")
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

	sqRes, err := r.SquashBranches(t.Context(), "main", "feat/two", "", "squash feat/two")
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
	for _, rf := range []string{domain.RefFormatReftable, domain.RefFormatFiles} {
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
			winRes, err := r.MergeBranches(t.Context(), "main", "feat/one", "", "winner merge")
			if err != nil {
				t.Fatalf("winner MergeBranches: %v", err)
			}

			// Simulate a second merger attempting CAS with the stale baseHash.
			featHead, err := r.ShowRefVerify("refs/heads/feat/one")
			if err != nil {
				t.Fatalf("ShowRefVerify feat/one: %v", err)
			}
			err = r.UpdateRefCAS(t.Context(), "refs/heads/main", featHead, staleOld)
			if !errors.Is(err, domain.ErrRefConflict) {
				t.Fatalf("expected domain.ErrRefConflict, got %v", err)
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

func TestDeleteRefCAS(t *testing.T) {
	for _, rf := range []string{domain.RefFormatReftable, domain.RefFormatFiles} {
		t.Run(rf, func(t *testing.T) {
			bare := filepath.Join(t.TempDir(), "delete-"+rf+".git")
			seedBareBranch(t, bare, rf)
			r, err := Open(bare)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			mainHead, err := r.ShowRefVerify("refs/heads/main")
			if err != nil {
				t.Fatal(err)
			}
			featHead, err := r.ShowRefVerify("refs/heads/feat/one")
			if err != nil {
				t.Fatal(err)
			}

			// The ref moved concurrently: nothing is deleted.
			if err := r.DeleteRefCAS(t.Context(), "refs/heads/feat/one", mainHead); !errors.Is(err, domain.ErrRefConflict) {
				t.Fatalf("stale delete = %v, want domain.ErrRefConflict", err)
			}
			if got, err := r.ShowRefVerify("refs/heads/feat/one"); err != nil || got != featHead {
				t.Fatalf("feat/one after stale delete = %s, %v", got, err)
			}

			if err := r.DeleteRefCAS(t.Context(), "refs/heads/feat/one", featHead); err != nil {
				t.Fatalf("DeleteRefCAS: %v", err)
			}
			if _, err := r.ShowRefVerify("refs/heads/feat/one"); err == nil {
				t.Fatal("feat/one still exists")
			}

			// A missing ref is a conflict too.
			if err := r.DeleteRefCAS(t.Context(), "refs/heads/feat/one", featHead); !errors.Is(err, domain.ErrRefConflict) {
				t.Fatalf("delete of a missing ref = %v, want domain.ErrRefConflict", err)
			}
		})
	}
}
