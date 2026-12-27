// Package forgetest is the conformance suite of domain.Forge adapters. Every
// adapter arranges the state of Fixture on a repository and passes Run.
package forgetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Harness gives the suite forges whose repository Repo holds the fixture.
type Harness struct {
	// Admin returns a forge whose token sees everything about Repo. Each
	// call returns a forge in the fixture state.
	Admin func(t *testing.T) domain.Forge
	// Restricted returns a forge whose token sees Repo but not who may
	// bypass its branch rules, nor its branch protection. Nil skips those tests.
	Restricted func(t *testing.T) domain.Forge
	// Repo holds the fixture; Missing does not exist.
	Repo, Missing domain.ForgeRepoRef
	// Fork is a fork of Repo.
	Fork domain.ForgeRepoRef
	// Creatable does not exist yet and may be created. Zero skips the
	// creation test of forges that can create repositories.
	Creatable domain.ForgeRepoRef
}

func ptr[T any](v T) *T { return &v }

// FixtureSettings are the repository settings every harness arranges.
func FixtureSettings() domain.ForgeRepoSettings {
	return domain.ForgeRepoSettings{
		DefaultBranch:       ptr("main"),
		Description:         ptr("Fixture repository"),
		Homepage:            ptr("https://example.com"),
		Topics:              ptr([]string{"combine", "forge"}),
		MergeMethods:        ptr([]domain.MergeMethod{domain.MergeMethodMerge, domain.MergeMethodRebase}),
		DeleteBranchOnMerge: ptr(true),
	}
}

// FixtureRules are the branch rules every harness arranges, sorted by name.
func FixtureRules() []domain.ForgeBranchRule {
	return []domain.ForgeBranchRule{
		{
			Name:                 "protect-trunk",
			Targets:              []string{domain.ForgeTargetDefaultBranch},
			RequirePullRequest:   ptr(true),
			RequiredApprovals:    ptr(1),
			RequiredStatusChecks: ptr([]string{"ci/test"}),
			BlockForcePush:       ptr(true),
			BlockDeletion:        ptr(true),
			LinearHistory:        ptr(true),
			BypassActors:         ptr([]domain.ForgeBypassActor{{Type: domain.ForgeActorApp, ID: "12345", Mode: domain.ForgeBypassModeAlways}}),
		},
		{
			Name:                 "releases",
			Targets:              []string{"!release/old", "release/*"},
			RequirePullRequest:   ptr(false),
			RequiredApprovals:    ptr(0),
			RequiredStatusChecks: ptr([]string{}),
			BlockForcePush:       ptr(true),
			BlockDeletion:        ptr(true),
			LinearHistory:        ptr(false),
			BypassActors:         ptr([]domain.ForgeBypassActor{}),
		},
	}
}

// The protected branches of FixtureProtection.
const (
	ProtectedBranch = "main"
	// ProtectedSlashBranch has a slash in its name.
	ProtectedSlashBranch = "release/1"
	// ProtectedNoChecks is protected, but requires no checks.
	ProtectedNoChecks = "docs"
)

// FixtureProtection are the checks that every harness makes branches require outside of
// the branch rules. Every other branch is unprotected.
func FixtureProtection() map[string][]string {
	return map[string][]string{
		ProtectedBranch:      {"legacy/build", "legacy/lint", "legacy/test"},
		ProtectedSlashBranch: {"legacy/release"},
		ProtectedNoChecks:    {},
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func knownFields(t *testing.T, kind string, got, all []string) {
	t.Helper()
	for _, f := range got {
		if !slices.Contains(all, f) {
			t.Errorf("%s field %q is not part of the forge model", kind, f)
		}
	}
}

// Run runs the conformance suite.
func Run(t *testing.T, h Harness) {
	t.Run("Kind", func(t *testing.T) {
		if h.Admin(t).Kind() == "" {
			t.Error("Kind() is empty")
		}
	})

	t.Run("Capabilities", func(t *testing.T) {
		c := h.Admin(t).Capabilities()
		if !c.ReadSettings || !c.ReadBranchRules {
			t.Fatalf("capabilities = %+v: every adapter must read settings and branch rules", c)
		}
		knownFields(t, "setting", c.SettingFields, domain.ForgeRepoSettingFields)
		knownFields(t, "branch rule", c.BranchRuleFields, domain.ForgeBranchRuleFields)
	})

	t.Run("Repo", func(t *testing.T) {
		got, err := h.Admin(t).GetRepo(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		visible := []domain.ForgeVisibility{domain.ForgePublic, domain.ForgeInternal, domain.ForgePrivate}
		if got.ID == "" || got.Ref != h.Repo || got.DefaultBranch != *FixtureSettings().DefaultBranch || !slices.Contains(visible, got.Visibility) {
			t.Errorf("repository = %+v", got)
		}
		if _, err := h.Admin(t).GetRepo(t.Context(), h.Missing); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("GetRepo of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
	})

	t.Run("Fork", func(t *testing.T) {
		f := h.Admin(t)
		repo, err := f.GetRepo(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		fork, err := f.GetRepo(t.Context(), h.Fork)
		if err != nil {
			t.Fatal(err)
		}
		if len(repo.ForkOf) != 0 || !slices.Contains(fork.ForkOf, repo.ID) || fork.ID == repo.ID {
			t.Errorf("fork = %+v of %+v", fork, repo)
		}
	})

	t.Run("RepoByID", func(t *testing.T) {
		f := h.Admin(t)
		want, err := f.GetRepo(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		if !want.CanPush || want.CreatedAt.IsZero() {
			t.Errorf("repository = %+v, want one that the token may push to, with its age", want)
		}
		if got, err := f.GetRepoByID(t.Context(), h.Repo.Host, want.ID); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("by ID = %+v, %v; want %+v", got, err, want)
		}
		if _, err := f.GetRepoByID(t.Context(), h.Repo.Host, "999999999"); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("GetRepoByID of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
	})

	t.Run("Account", func(t *testing.T) {
		got, err := h.Admin(t).GetAccount(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID == "" || got.Login == "" || got.ID == got.Login {
			t.Errorf("account = %+v", got)
		}
		again, err := h.Admin(t).GetAccount(t.Context(), h.Repo)
		if err != nil || *again != *got {
			t.Errorf("account = %+v, %v, want %+v again", again, err, got)
		}
		if info, err := h.Admin(t).GetRepo(t.Context(), h.Repo); err != nil || !info.CanPush {
			t.Errorf("an administrator can't push: %+v, %v", info, err)
		}
		if h.Restricted != nil {
			if info, err := h.Restricted(t).GetRepo(t.Context(), h.Repo); err != nil || info.CanPush {
				t.Errorf("a reader can push: %+v, %v", info, err)
			}
		}
	})

	t.Run("RepoSettings", func(t *testing.T) {
		got, err := h.Admin(t).GetRepoSettings(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		domain.NormalizeForgeSettings(got)
		if want := FixtureSettings(); !reflect.DeepEqual(*got, want) {
			t.Errorf("settings =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
		}
	})

	t.Run("BranchRules", func(t *testing.T) {
		got, err := h.Admin(t).ListBranchRules(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		if want := FixtureRules(); !reflect.DeepEqual(got, want) {
			t.Errorf("rules =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
		}
	})

	t.Run("RestrictedBypassUnknown", func(t *testing.T) {
		if h.Restricted == nil {
			t.Skip("harness has no restricted token")
		}
		got, err := h.Restricted(t).ListBranchRules(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		want := FixtureRules()
		for i := range want {
			want[i].BypassActors = nil
			want[i].Unknown = []string{domain.ForgeRuleBypassActors}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("rules seen without admin rights =\n%s\nwant bypass actors unknown, not empty:\n%s", asJSON(t, got), asJSON(t, want))
		}
	})

	t.Run("BranchProtectionChecks", func(t *testing.T) {
		want := FixtureProtection()
		want["unprotected"], want["feat/unprotected"] = []string{}, []string{}
		for branch, checks := range want {
			got, err := h.Admin(t).BranchProtectionChecks(t.Context(), h.Repo, branch)
			if err != nil || got == nil || !slices.Equal(got, checks) {
				t.Errorf("checks of %s = %#v, %v; want %v", branch, got, err, checks)
			}
		}
		if h.Restricted == nil {
			return
		}
		if got, err := h.Restricted(t).BranchProtectionChecks(t.Context(), h.Repo, ProtectedBranch); !errors.Is(err, domain.ErrForgeAccessDenied) {
			t.Errorf("without admin rights = %v, %v; want ErrForgeAccessDenied", got, err)
		}
	})

	t.Run("MissingRepo", func(t *testing.T) {
		f := h.Admin(t)
		if _, err := f.GetRepoSettings(t.Context(), h.Missing); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("GetRepoSettings of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
		if _, err := f.ListBranchRules(t.Context(), h.Missing); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("ListBranchRules of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
		if _, err := f.BranchProtectionChecks(t.Context(), h.Missing, ProtectedBranch); !errors.Is(err, domain.ErrForgeRepoNotFound) {
			t.Errorf("BranchProtectionChecks of a missing repo = %v, want ErrForgeRepoNotFound", err)
		}
	})

	t.Run("CanceledContext", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := h.Admin(t).GetRepoSettings(ctx, h.Repo); err == nil {
			t.Error("GetRepoSettings with a canceled context succeeded")
		}
	})

	t.Run("ApplySettings", func(t *testing.T) {
		f := h.Admin(t)
		change := domain.ForgeRepoSettings{Description: ptr("Changed by the conformance suite")}
		err := f.ApplySettings(t.Context(), h.Repo, change)
		if !f.Capabilities().WriteSettings {
			if !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("ApplySettings without the capability = %v, want ErrUnsupported", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.GetRepoSettings(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		want := FixtureSettings()
		want.Description = change.Description
		domain.NormalizeForgeSettings(got)
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("settings after apply =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
		}
	})

	t.Run("ApplyBranchRules", func(t *testing.T) {
		f := h.Admin(t)
		want := FixtureRules()[:1]
		want[0].RequiredApprovals = ptr(2)
		err := f.ApplyBranchRules(t.Context(), h.Repo, want)
		caps := f.Capabilities()
		if !caps.WriteBranchRules {
			if !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("ApplyBranchRules without the capability = %v, want ErrUnsupported", err)
			}
			return
		}
		if !slices.Equal(caps.BranchRuleFields, domain.ForgeBranchRuleFields) {
			if !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("ApplyBranchRules with fields the forge cannot express = %v, want ErrUnsupported", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := f.ListBranchRules(t.Context(), h.Repo)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("rules after apply =\n%s\nwant\n%s", asJSON(t, got), asJSON(t, want))
		}
	})

	t.Run("CreateRepo", func(t *testing.T) {
		f := h.Admin(t)
		if !f.Capabilities().CreateRepo {
			if _, err := f.CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: h.Missing}); !errors.Is(err, domain.ErrUnsupported) {
				t.Fatalf("CreateRepo without the capability = %v, want ErrUnsupported", err)
			}
			return
		}
		if _, err := f.CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: h.Repo}); !errors.Is(err, domain.ErrForgeRepoExists) {
			t.Errorf("CreateRepo of an existing repo = %v, want ErrForgeRepoExists", err)
		}
		if h.Creatable == (domain.ForgeRepoRef{}) {
			return
		}
		created, err := f.CreateRepo(t.Context(), domain.ForgeCreateRepoRequest{Ref: h.Creatable, Description: "Created by the conformance suite", Private: true})
		if err != nil {
			t.Fatal(err)
		}
		if created.Ref != h.Creatable || created.ID == "" || !created.Private || created.CloneURL == "" {
			t.Errorf("created = %+v", created)
		}
	})
}
