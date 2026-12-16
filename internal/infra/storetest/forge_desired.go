// Package storetest holds store tests that every domain.Store implementation runs.
package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ForgeDesired tests the domain.ForgeDesiredStore of s, which must not hold
// any repository named forge-desired-a or forge-desired-b.
func ForgeDesired(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	repoA := &domain.Repo{Name: "forge-desired-a"}
	repoB := &domain.Repo{Name: "forge-desired-b"}
	for _, r := range []*domain.Repo{repoA, repoB} {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatalf("CreateRepo: %v", err)
		}
	}

	if _, err := s.GetLatestForgeDesired(ctx, repoA.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("latest without revisions = %v, want ErrNotFound", err)
	}
	at := time.Unix(1765900000, 0).UTC()
	revs := []*domain.ForgeDesiredRevision{
		{RepoID: repoA.ID, Revision: 1, SettingsJSON: `{"branch_rules":null}`, CreatedBy: "alice", Note: "first", CreatedAt: at},
		{RepoID: repoA.ID, Revision: 2, SettingsJSON: `{"branch_rules":[]}`, CreatedBy: "bob", CreatedAt: at.Add(time.Minute)},
		{RepoID: repoB.ID, Revision: 1, SettingsJSON: `{}`, CreatedBy: "carol", CreatedAt: at},
	}
	for _, r := range revs {
		if err := s.CreateForgeDesiredRevision(ctx, r); err != nil {
			t.Fatalf("CreateForgeDesiredRevision(%d/%d): %v", r.RepoID, r.Revision, err)
		}
	}
	dup := *revs[1]
	if err := s.CreateForgeDesiredRevision(ctx, &dup); !errors.Is(err, domain.ErrForgeDesiredConflict) {
		t.Fatalf("duplicate revision = %v, want ErrForgeDesiredConflict", err)
	}

	latest, err := s.GetLatestForgeDesired(ctx, repoA.ID)
	if err != nil || *latest != *revs[1] {
		t.Fatalf("latest = %+v, %v, want %+v", latest, err, revs[1])
	}
	list, err := s.ListForgeDesiredRevisions(ctx, repoA.ID)
	if err != nil || len(list) != 2 || *list[0] != *revs[1] || *list[1] != *revs[0] {
		t.Fatalf("history = %+v, %v", list, err)
	}

	ids, err := s.ListForgeDesiredRepoIDs(ctx)
	if err != nil || !containsAll(ids, repoA.ID, repoB.ID) {
		t.Fatalf("repo IDs = %v, %v", ids, err)
	}

	// Revisions go with their repository.
	if err := s.DeleteRepoByName(ctx, repoB.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetLatestForgeDesired(ctx, repoB.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("latest of a deleted repo = %v, want ErrNotFound", err)
	}
	if err := s.DeleteRepoByName(ctx, repoA.Name); err != nil {
		t.Fatal(err)
	}
}

func containsAll(ids []int64, want ...int64) bool {
	for _, w := range want {
		found := false
		for _, id := range ids {
			found = found || id == w
		}
		if !found {
			return false
		}
	}
	return true
}
