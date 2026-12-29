package storetest

import (
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// PullRequests tests the persisted SHAs of merged and closed pull requests
// and ListAllPullRequests of s, which must not hold any repository named
// pr-store-a, pr-store-b or pr-store-c.
func PullRequests(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	author, err := s.UpsertIdentity(ctx, "pr-store-author", "pr-store-author", "", "user")
	if err != nil {
		t.Fatalf("UpsertIdentity: %v", err)
	}
	repos := []*domain.Repo{{Name: "pr-store-a"}, {Name: "pr-store-b"}, {Name: "pr-store-c"}}
	for _, r := range repos {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatalf("CreateRepo: %v", err)
		}
	}
	create := func(repo *domain.Repo, title string) *domain.PullRequest {
		t.Helper()
		pr := &domain.PullRequest{
			RepoID: repo.ID, AuthorID: author.ID, Title: title, SourceBranch: "feat", TargetBranch: "main",
			Status: domain.PullRequestStatusOpen,
		}
		if err := s.CreatePullRequest(ctx, pr); err != nil {
			t.Fatalf("CreatePullRequest: %v", err)
		}
		return pr
	}
	a1 := create(repos[0], "a1")
	create(repos[1], "b1")
	create(repos[0], "a2")
	create(repos[2], "c1")

	got, err := s.GetPullRequestByNumber(ctx, repos[0].ID, a1.Number)
	if err != nil || got.BaseSHA != "" || got.HeadSHA != "" {
		t.Fatalf("open PR = %+v, %v", got, err)
	}

	// Merging persists the SHAs; updated_at moves a1 to the front.
	time.Sleep(1100 * time.Millisecond)
	const base, head = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	now := time.Now()
	a1.Status, a1.MergedAt, a1.BaseSHA, a1.HeadSHA = domain.PullRequestStatusMerged, &now, base, head
	if err := s.UpdatePullRequest(ctx, a1); err != nil {
		t.Fatalf("UpdatePullRequest: %v", err)
	}
	got, err = s.GetPullRequestByNumber(ctx, repos[0].ID, a1.Number)
	if err != nil || got.BaseSHA != base || got.HeadSHA != head || got.Status != domain.PullRequestStatusMerged {
		t.Fatalf("merged PR = %+v, %v", got, err)
	}

	list := func(opts domain.AllPullRequestsOptions) []string {
		t.Helper()
		prs, err := s.ListAllPullRequests(ctx, opts)
		if err != nil {
			t.Fatalf("ListAllPullRequests: %v", err)
		}
		var out []string
		for _, pr := range prs {
			out = append(out, pr.Title)
		}
		return out
	}
	ab := []int64{repos[0].ID, repos[1].ID}
	if got := list(domain.AllPullRequestsOptions{RepoIDs: ab, Limit: 10}); !slices.Equal(got, []string{"a1", "a2", "b1"}) {
		t.Errorf("all = %v, want [a1 a2 b1]", got)
	}
	open := domain.PullRequestStatusOpen
	if got := list(domain.AllPullRequestsOptions{RepoIDs: ab, Status: &open, Limit: 10}); !slices.Equal(got, []string{"a2", "b1"}) {
		t.Errorf("open = %v, want [a2 b1]", got)
	}
	if got := list(domain.AllPullRequestsOptions{RepoIDs: ab, Limit: 1, Offset: 1}); !slices.Equal(got, []string{"a2"}) {
		t.Errorf("page 2 = %v, want [a2]", got)
	}
	if got := list(domain.AllPullRequestsOptions{Limit: 10}); len(got) != 0 {
		t.Errorf("no repos = %v", got)
	}
	count := func(opts domain.AllPullRequestsOptions) int {
		t.Helper()
		n, err := s.CountAllPullRequests(ctx, opts)
		if err != nil {
			t.Fatalf("CountAllPullRequests: %v", err)
		}
		return n
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Limit: 1, Offset: 1}); n != 3 {
		t.Errorf("count all = %d, want 3", n)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Status: &open}); n != 2 {
		t.Errorf("count open = %d, want 2", n)
	}
	if n := count(domain.AllPullRequestsOptions{}); n != 0 {
		t.Errorf("count no repos = %d, want 0", n)
	}
	// Query matches title, branches and author username, case-insensitively,
	// and treats LIKE wildcards literally.
	if got := list(domain.AllPullRequestsOptions{RepoIDs: ab, Query: "A2", Limit: 10}); !slices.Equal(got, []string{"a2"}) {
		t.Errorf("q=A2 = %v, want [a2]", got)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Query: "FEA"}); n != 3 {
		t.Errorf("count q=FEA (branch) = %d, want 3", n)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Query: "store-author"}); n != 3 {
		t.Errorf("count q=store-author (author) = %d, want 3", n)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Query: "%"}); n != 0 {
		t.Errorf("count q=%% = %d, want 0", n)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: ab, Query: "a_"}); n != 0 {
		t.Errorf("count q=a_ = %d, want 0", n)
	}

	// NumberPrefix matches the start of the number, the lowest number first,
	// although a1 was updated last.
	for range 9 {
		create(repos[0], "more")
	}
	numbers := func(opts domain.AllPullRequestsOptions) []int64 {
		t.Helper()
		prs, err := s.ListAllPullRequests(ctx, opts)
		if err != nil {
			t.Fatalf("ListAllPullRequests: %v", err)
		}
		var out []int64
		for _, pr := range prs {
			out = append(out, pr.Number)
		}
		return out
	}
	onlyA := []int64{repos[0].ID}
	if got := numbers(domain.AllPullRequestsOptions{RepoIDs: onlyA, NumberPrefix: "1", Limit: 10}); !slices.Equal(got, []int64{1, 10, 11}) {
		t.Errorf("number prefix 1 = %v, want [1 10 11]", got)
	}
	if got := numbers(domain.AllPullRequestsOptions{RepoIDs: onlyA, NumberPrefix: "1", Status: &open, Limit: 1}); !slices.Equal(got, []int64{10}) {
		t.Errorf("open with number prefix 1 = %v, want [10]", got)
	}
	if n := count(domain.AllPullRequestsOptions{RepoIDs: onlyA, NumberPrefix: "%"}); n != 0 {
		t.Errorf("count number prefix %% = %d, want 0", n)
	}

	// Reopening clears them.
	a1.Status, a1.MergedAt, a1.BaseSHA, a1.HeadSHA = domain.PullRequestStatusOpen, nil, "", ""
	if err := s.UpdatePullRequest(ctx, a1); err != nil {
		t.Fatalf("UpdatePullRequest: %v", err)
	}
	if got, err := s.GetPullRequestByNumber(ctx, repos[0].ID, a1.Number); err != nil || got.BaseSHA != "" || got.HeadSHA != "" {
		t.Errorf("reopened PR = %+v, %v", got, err)
	}
}
