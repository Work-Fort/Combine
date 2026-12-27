package storetest

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// RepoProject tests the Hive project of the repositories of s, which must not
// hold any named project-*.
func RepoProject(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	owner, err := s.UpsertIdentity(ctx, "project-owner", "project-owner", "Owner", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	want := func(name, project string) *domain.Repo {
		t.Helper()
		r, err := s.GetRepoByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if r.ProjectID != project || r.ProjectName != "label" {
			t.Errorf("%s: project %q (%q), want %q", name, r.ProjectID, r.ProjectName, project)
		}
		return r
	}
	for _, r := range []*domain.Repo{
		{Name: "project-none", ProjectName: "label"},
		{Name: "project-one", ProjectName: "label", ProjectID: "prj_1"},
		{Name: "project-owned", ProjectName: "label", ProjectID: "prj_1", IdentityID: &owner.ID},
	} {
		if err := s.CreateRepo(ctx, r); err != nil {
			t.Fatal(err)
		}
		want(r.Name, r.ProjectID)
	}

	old := want("project-one", "prj_1")
	if err := s.Transaction(ctx, func(tx domain.Store) error { return tx.SetRepoProject(ctx, old.ID, "prj_2") }); err != nil {
		t.Fatal(err)
	}
	want("project-one", "prj_2")
	want("project-owned", "prj_1")
	// Writing an old copy back, here with another name, keeps the new project.
	old.Name = "project-renamed"
	if err := s.UpdateRepo(ctx, old); err != nil {
		t.Fatal(err)
	}
	want("project-renamed", "prj_2")
	if err := s.SetRepoProject(ctx, old.ID, ""); err != nil {
		t.Fatal(err)
	}
	want("project-renamed", "")
	if err := s.SetRepoProject(ctx, 1<<30, "prj_1"); !errors.Is(err, domain.ErrRepoNotFound) {
		t.Errorf("a missing repository: %v", err)
	}
}
