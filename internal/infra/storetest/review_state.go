package storetest

import (
	"reflect"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ReviewState tests the saved review states of s, which must not hold a
// repository named review-state.
func ReviewState(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	repo := &domain.Repo{Name: "review-state"}
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, name := range []string{"review-state-a", "review-state-b"} {
		u, err := s.UpsertIdentity(ctx, "uuid-"+name, name, "", "user")
		if err != nil {
			t.Fatal(err)
		}
		users = append(users, u.ID)
	}
	var prs []int64
	for _, branch := range []string{"one", "two"} {
		pr := &domain.PullRequest{RepoID: repo.ID, AuthorID: users[0], Title: "pr", SourceBranch: branch, TargetBranch: "main", Status: domain.PullRequestStatusOpen}
		if err := s.CreatePullRequest(ctx, pr); err != nil {
			t.Fatal(err)
		}
		prs = append(prs, pr.ID)
	}
	put := func(st domain.SavedReviewState) {
		t.Helper()
		if err := s.PutSavedReviewState(ctx, &st); err != nil {
			t.Fatal(err)
		}
	}
	want := func(want domain.SavedReviewState) {
		t.Helper()
		got, err := s.GetSavedReviewState(ctx, want.PRID, want.IdentityID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.ViewedFiles) == 0 {
			got.ViewedFiles = nil
		}
		if len(got.Drafts) == 0 {
			got.Drafts = nil
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("state = %+v, want %+v", *got, want)
		}
	}

	none := domain.SavedReviewState{PRID: prs[0], IdentityID: users[0]}
	want(none)
	// Without a state there is nothing to clear, and none is made.
	if err := s.ClearReviewDrafts(ctx, prs[0], users[0]); err != nil {
		t.Fatal(err)
	}
	want(none)

	first := domain.SavedReviewState{
		PRID: prs[0], IdentityID: users[0], HeadSHA: "aaa", ViewedFiles: []string{"README.md", "größe \"1\".ts"},
		Drafts: []domain.ReviewDraft{
			{ID: "d1", Path: "README.md", Line: 3, Side: "right", Body: "one\ntwo"},
			{ID: "d2", Path: "a.go", Line: 7, Side: "left", Body: "why?"},
		},
	}
	otherUser := domain.SavedReviewState{PRID: prs[0], IdentityID: users[1], HeadSHA: "aaa", ViewedFiles: []string{"b.go"}, Drafts: first.Drafts[:1]}
	otherPR := domain.SavedReviewState{PRID: prs[1], IdentityID: users[0], HeadSHA: "bbb", Drafts: first.Drafts[1:]}
	for _, st := range []domain.SavedReviewState{first, otherUser, otherPR} {
		put(st)
	}
	want(first)
	want(otherUser)
	want(otherPR)

	// A put replaces everything.
	second := domain.SavedReviewState{PRID: prs[0], IdentityID: users[0], HeadSHA: "ccc", ViewedFiles: []string{"c.go"}, Drafts: first.Drafts[1:]}
	put(second)
	want(second)

	// Clearing the drafts touches neither the files nor another state.
	if err := s.Transaction(ctx, func(tx domain.Store) error { return tx.ClearReviewDrafts(ctx, prs[0], users[0]) }); err != nil {
		t.Fatal(err)
	}
	second.Drafts = nil
	want(second)
	want(otherUser)
	want(otherPR)

	put(none)
	want(none)

	// The states go with their pull request.
	if err := s.DeleteRepoByName(ctx, repo.Name); err != nil {
		t.Fatal(err)
	}
	want(domain.SavedReviewState{PRID: prs[0], IdentityID: users[1]})
	want(domain.SavedReviewState{PRID: prs[1], IdentityID: users[0]})
}
