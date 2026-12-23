package storetest

import (
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ForgeCIStates tests the domain.ForgeCIStateStore and
// ReviewStore.ListReviewVerdicts of s, which must not hold any repository
// named forge-ci-state-a or forge-ci-state-b.
func ForgeCIStates(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	repo := &domain.Repo{Name: "forge-ci-state-a"}
	other := &domain.Repo{Name: "forge-ci-state-b"}
	for _, r := range []*domain.Repo{repo, other} {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Unix(1765900000, 0).UTC()
	put := func(repo, sha, state string, at time.Time) {
		t.Helper()
		if err := s.PutForgeCIState(ctx, &domain.ForgeCIState{Repo: repo, SHA: sha, State: state, CheckedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(want ...domain.ForgeCIState) {
		t.Helper()
		all, err := s.ListForgeCIStates(ctx, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var got []domain.ForgeCIState
		for _, st := range all {
			if strings.HasPrefix(st.Repo, "forge-ci-state-") {
				got = append(got, *st)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("states = %+v, want %+v", got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("state %d = %+v, want %+v", i, got[i], want[i])
			}
		}
	}
	put(repo.Name, "aaaaaaa", "pending", at)
	put(repo.Name, "aaaaaaa", "success", at.Add(time.Minute))
	put(repo.Name, "aaaaaaa", "failing", at) // older: ignored
	put(repo.Name, "bbbbbbb", "", at)
	put(other.Name, "aaaaaaa", "failing", at.Add(2*time.Minute))
	put("forge-ci-state-missing", "aaaaaaa", "failing", at)
	a := domain.ForgeCIState{Repo: repo.Name, SHA: "aaaaaaa", State: "success", CheckedAt: at.Add(time.Minute)}
	b := domain.ForgeCIState{Repo: repo.Name, SHA: "bbbbbbb", CheckedAt: at}
	o := domain.ForgeCIState{Repo: other.Name, SHA: "aaaaaaa", State: "failing", CheckedAt: at.Add(2 * time.Minute)}
	want(o, a, b)
	if l, err := s.ListForgeCIStates(ctx, 1); err != nil || len(l) != 1 {
		t.Errorf("limit 1 = %v, %v", l, err)
	}
	if err := s.PruneForgeCIStates(ctx, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	want(o, a)
	// States go with their repository.
	if err := s.DeleteRepoByName(ctx, other.Name); err != nil {
		t.Fatal(err)
	}
	want(a)

	user, err := s.UpsertIdentity(ctx, "uuid-ci-state", "ci-state", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, states := range [][]domain.ReviewState{
		{domain.ReviewStateChangesRequested, domain.ReviewStateApproved}, {domain.ReviewStateCommented}, nil,
	} {
		pr := &domain.PullRequest{
			RepoID: repo.ID, AuthorID: user.ID, Title: "pr", SourceBranch: string(rune('a' + i)), TargetBranch: "main",
			Status: domain.PullRequestStatusOpen,
		}
		if err := s.CreatePullRequest(ctx, pr); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, pr.ID)
		for _, state := range states {
			if err := s.CreateReview(ctx, &domain.PullRequestReview{PRID: pr.ID, AuthorID: user.ID, State: state}); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := s.ListReviewVerdicts(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if r := got[ids[0]]; len(got) != 2 || len(r) != 2 || r[1].State != domain.ReviewStateApproved || len(got[ids[1]]) != 1 {
		t.Errorf("verdicts = %+v", got)
	}
	if got, err := s.ListReviewVerdicts(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("no pull requests = %v, %v", got, err)
	}
	if err := s.DeleteRepoByName(ctx, repo.Name); err != nil {
		t.Fatal(err)
	}
}
