package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// MergeCeiling tests how s stores who may merge. It must not hold a repository
// named merge-ceiling.
func MergeCeiling(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	// Only SetMergeCeiling sets it.
	if err := s.CreateRepo(ctx, &domain.Repo{Name: "merge-ceiling", MergeCeiling: 1, MergeCeilingRevision: 5}); err != nil {
		t.Fatal(err)
	}
	check := func(ceiling domain.MergeCeiling, revision int64) *domain.Repo {
		t.Helper()
		byName, err := s.GetRepoByName(ctx, "merge-ceiling")
		if err != nil {
			t.Fatal(err)
		}
		repo, err := s.GetRepoByID(ctx, byName.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range []*domain.Repo{byName, repo} {
			if r.Name != "merge-ceiling" || r.MergeCeiling != ceiling || r.MergeCeilingRevision != revision || (r.MergeCeilingUpdatedAt != nil) != (revision > 0) {
				t.Errorf("repo = %+v, want ceiling %d, revision %d", r, ceiling, revision)
			}
		}
		return repo
	}
	stale := check(domain.MergeCeilingUnset, 0)

	at := time.Unix(1766900000, 0)
	set := func(id int64, ceiling domain.MergeCeiling, expected int64) error {
		return s.SetMergeCeiling(ctx, domain.MergeCeilingChange{RepoID: id, Ceiling: ceiling, ExpectedRevision: expected, At: at})
	}
	if err := set(stale.ID, domain.MergeCeilingHuman, 0); err != nil {
		t.Fatal(err)
	}
	if got := check(domain.MergeCeilingHuman, 1); !got.MergeCeilingUpdatedAt.Equal(at) {
		t.Errorf("updated at %v, want %v", got.MergeCeilingUpdatedAt, at)
	}
	for _, expected := range []int64{0, 2, -1} {
		if err := set(stale.ID, domain.MergeCeilingLead, expected); !errors.Is(err, domain.ErrMergeCeilingStale) {
			t.Errorf("set with revision %d = %v, want ErrMergeCeilingStale", expected, err)
		}
	}
	if err := set(stale.ID+1000, domain.MergeCeilingLead, 0); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("set on a missing repository = %v", err)
	}
	if _, err := s.GetRepoByID(ctx, stale.ID+1000); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("get a missing repository = %v", err)
	}

	// Saving a copy from before the change doesn't undo it.
	stale.Description = "edited"
	if err := s.UpdateRepo(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if got := check(domain.MergeCeilingHuman, 1); got.Description != "edited" {
		t.Errorf("description = %q", got.Description)
	}
	// A value from a later version is kept.
	if err := set(stale.ID, 9, 1); err != nil {
		t.Fatal(err)
	}
	check(9, 2)
}
