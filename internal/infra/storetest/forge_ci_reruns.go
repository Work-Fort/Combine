package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ForgeCIReruns tests the domain.ForgeCIRerunStore of s, which must not hold
// any repository named forge-ci-rerun-a or forge-ci-rerun-b.
func ForgeCIReruns(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	repoA := &domain.Repo{Name: "forge-ci-rerun-a"}
	repoB := &domain.Repo{Name: "forge-ci-rerun-b"}
	for _, r := range []*domain.Repo{repoA, repoB} {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatalf("CreateRepo: %v", err)
		}
	}
	const sha = "0123456789abcdef0123456789abcdef01234567"
	count := func(repoID int64, sha string, want, wantMax int) {
		t.Helper()
		n, maxSeq, err := s.CountForgeCIReruns(ctx, repoID, sha)
		if err != nil || n != want || maxSeq != wantMax {
			t.Fatalf("CountForgeCIReruns = %d, %d, %v; want %d, %d", n, maxSeq, err, want, wantMax)
		}
	}
	count(repoA.ID, sha, 0, 0)

	at := time.Unix(1765900000, 0).UTC()
	for _, r := range []*domain.ForgeCIRerun{
		{RepoID: repoA.ID, HeadSHA: sha, Seq: 1, RunID: 11, ActorID: "uuid-lead", ActorName: "lead", CreatedAt: at},
		{RepoID: repoA.ID, HeadSHA: sha, Seq: 2, RunID: 12, ActorID: "uuid-flow", ActorName: "flow", CreatedAt: at},
		{RepoID: repoB.ID, HeadSHA: sha, Seq: 1, RunID: 21, CreatedAt: at},
	} {
		if err := s.CreateForgeCIRerun(ctx, r); err != nil {
			t.Fatalf("CreateForgeCIRerun(%d/%d): %v", r.RepoID, r.Seq, err)
		}
	}
	dup := &domain.ForgeCIRerun{RepoID: repoA.ID, HeadSHA: sha, Seq: 2, RunID: 13, CreatedAt: at}
	if err := s.CreateForgeCIRerun(ctx, dup); !errors.Is(err, domain.ErrForgeCIRerunConflict) {
		t.Fatalf("duplicate seq = %v, want ErrForgeCIRerunConflict", err)
	}
	count(repoA.ID, sha, 2, 2)
	count(repoB.ID, sha, 1, 1)
	count(repoA.ID, "other", 0, 0)

	if err := s.DeleteForgeCIRerun(ctx, repoA.ID, sha, 2); err != nil {
		t.Fatal(err)
	}
	count(repoA.ID, sha, 1, 1)

	// A gap lowers the count but not the highest sequence number.
	again := &domain.ForgeCIRerun{RepoID: repoA.ID, HeadSHA: sha, Seq: 2, RunID: 14, CreatedAt: at}
	if err := s.CreateForgeCIRerun(ctx, again); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteForgeCIRerun(ctx, repoA.ID, sha, 1); err != nil {
		t.Fatal(err)
	}
	count(repoA.ID, sha, 1, 2)

	// Re-runs go with their repository.
	if err := s.DeleteRepoByName(ctx, repoB.Name); err != nil {
		t.Fatal(err)
	}
	count(repoB.ID, sha, 0, 0)
	if err := s.DeleteRepoByName(ctx, repoA.Name); err != nil {
		t.Fatal(err)
	}
}
