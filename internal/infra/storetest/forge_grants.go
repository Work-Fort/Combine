package storetest

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ForgeGrants checks domain.ForgeGrantStore and what a repository keeps about it.
func ForgeGrants(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	at := time.UnixMilli(1_800_000_000_123)
	owner := domain.CredentialOwner{Issuer: "https://id.example.test", Subject: uuid.NewString()}
	other := domain.CredentialOwner{Issuer: "https://other-id.example.test", Subject: owner.Subject}
	grant := func(owner domain.CredentialOwner, created time.Time) *domain.ForgeGrant {
		g := &domain.ForgeGrant{
			ID: uuid.NewString(), Credential: uuid.NewString(), Owner: owner, AccountID: "acct-1", AccountLogin: "one", TeamID: "tm_1",
			Provider: "github", Scope: "acme/orbit", New: true, Name: "acme/orbit", Visibility: domain.ForgePrivate,
			UpstreamRepoID: "gh-1", UpstreamName: "maker/comet", UpstreamVisibility: domain.ForgePrivate,
			Actions: []domain.ForgeGrantAction{domain.GrantSync, domain.GrantCreateRepository}, Eligibility: domain.GrantProjectLeads,
			State: domain.GrantPending, CreatedAt: created, PendingUntil: created.Add(time.Hour), Revision: 1,
		}
		if err := s.CreateForgeGrant(ctx, g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	same := func(what string, got, want *domain.ForgeGrant) {
		t.Helper()
		got, want = new(*got), new(*want)
		for _, times := range [][2]*time.Time{
			{&got.CreateAt, &want.CreateAt}, {&got.CreatedAt, &want.CreatedAt}, {&got.PendingUntil, &want.PendingUntil}, {&got.EndedAt, &want.EndedAt},
		} {
			if !times[0].Equal(*times[1]) || times[0].IsZero() != times[1].IsZero() {
				t.Errorf("%s: time = %s, want %s", what, times[0], times[1])
			}
			*times[0] = *times[1]
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v", what, got, want)
		}
	}
	read := func(id string) *domain.ForgeGrant {
		t.Helper()
		g, err := s.LockForgeGrant(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}

	// Two of the same moment, so that pages must not lose one.
	a, b, c := grant(owner, at), grant(owner, at), grant(owner, at.Add(time.Second))
	grant(other, at)
	same("a new grant", read(a.ID), a)
	if _, err := s.LockForgeGrant(ctx, "x"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a missing grant: %v", err)
	}
	var seen []string
	for after := ""; ; {
		page, err := s.ListForgeGrants(ctx, owner, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		after = page[0].ID
		if seen = append(seen, after); len(seen) > 3 {
			break
		}
	}
	second, third := max(a.ID, b.ID), min(a.ID, b.ID)
	if want := []string{c.ID, second, third}; !reflect.DeepEqual(seen, want) {
		t.Errorf("pages = %v, want %v", seen, want)
	}

	repo := &domain.Repo{Name: uuid.NewString(), UpstreamURL: "https://git.example.test/acme/orbit.git", UpstreamByGrant: true}
	if err := s.CreateRepo(ctx, repo); err != nil {
		t.Fatal(err)
	}
	stored, err := s.GetRepoByName(ctx, repo.Name)
	if err != nil || !stored.UpstreamByGrant {
		t.Fatalf("repository = %+v, %v", stored, err)
	}
	stored.UpstreamByGrant = false
	if err := s.UpdateRepo(ctx, stored); err != nil {
		t.Fatal(err)
	}
	if stored, err = s.GetRepoByID(ctx, stored.ID); err != nil || !stored.UpstreamByGrant {
		t.Errorf("an update changed that only a grant reaches it: %v", err)
	}

	a.State, a.ProjectID, a.RepoID, a.ForgeRepoID, a.Name, a.Visibility = domain.GrantActive, "prj-1", stored.ID, "gh-1", "acme/comet", domain.ForgePublic
	a.DefaultBranch, a.Actions, a.Operation, a.Import, a.CreateAt, a.Revision = "trunk", a.Actions[:1], "op-1", true, at, 2
	if err := s.SaveForgeGrant(ctx, a); err != nil {
		t.Fatal(err)
	}
	same("a bound grant", read(a.ID), a)
	a.UpstreamRepoID, a.UpstreamName, a.UpstreamVisibility = "gh-2", "maker/orbit", domain.ForgePublic
	if err := s.SaveForgeGrant(ctx, a); err != nil {
		t.Fatal(err)
	}
	same("a grant for a fork", read(a.ID), a)
	if list, err := s.ListRepoForgeGrants(ctx, stored.ID); err != nil || len(list) != 1 || list[0].ID != a.ID {
		t.Errorf("grants of the repository = %v, %v", list, err)
	}
	b.State = domain.GrantActive // without a repository
	if err := s.SaveForgeGrant(ctx, b); err == nil {
		t.Error("a grant without a repository is active")
	}

	open := func(id string) bool {
		t.Helper()
		list, err := s.ListOpenForgeGrants(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range list {
			if g.ID == id {
				return true
			}
		}
		return false
	}
	a.State, a.EndedAt, a.EndedReason = domain.GrantInvalidated, at.Add(time.Minute), "test"
	if err := s.SaveForgeGrant(ctx, a); err != nil {
		t.Fatal(err)
	}
	same("an ended grant", read(a.ID), a)
	if list, err := s.ListRepoForgeGrants(ctx, stored.ID); err != nil || len(list) != 0 || !open(a.ID) {
		t.Errorf("after the end: grants of the repository = %v, %v", list, err)
	}
	a.Disposed = true
	if err := s.SaveForgeGrant(ctx, a); err != nil || open(a.ID) {
		t.Errorf("still open: %v", err)
	}
	a.ID = "x"
	if err := s.SaveForgeGrant(ctx, a); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("save a missing grant: %v", err)
	}
}
