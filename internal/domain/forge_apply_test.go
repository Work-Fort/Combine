package domain_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var applyCaps = domain.ForgeCapabilities{
	WriteSettings: true, WriteBranchRules: true,
	SettingFields: domain.ForgeRepoSettingFields, BranchRuleFields: domain.ForgeBranchRuleFields,
}

var applyRef = domain.ForgeRepoRef{Host: "forge.test", Owner: "acme", Name: "app"}

func to[T any](v T) *T { return &v }

func liveRule(id, name string, targets ...string) domain.ForgeLiveRule {
	return domain.ForgeLiveRule{ID: id, Ownership: domain.ForgeRuleRepoOwned, Rule: domain.ForgeBranchRule{
		Name: name, Targets: targets, RequirePullRequest: to(false), RequiredApprovals: to(0), RequiredStatusChecks: &[]string{},
		BlockForcePush: to(false), BlockDeletion: to(false), LinearHistory: to(false), BypassActors: &[]domain.ForgeBypassActor{},
	}}
}

func applyFixture(rules ...domain.ForgeLiveRule) (domain.ForgeApplyInputs, domain.ForgeLiveState) {
	return domain.ForgeApplyInputs{RepoID: 1, Upstream: applyRef, Revision: 1, Publish: domain.ForgePublishTarget{DefaultBranch: "main"}},
		domain.ForgeLiveState{
			Upstream: domain.ForgeUpstreamIdentity{Forge: "test", RepoID: "1", Ref: applyRef},
			Settings: domain.ForgeRepoSettings{DefaultBranch: to("main"), Topics: &[]string{"b", "a"}},
			Rules:    rules,
		}
}

func wantRefusal(t *testing.T, err error, want domain.ForgeApplyRefusal) {
	t.Helper()
	var refused *domain.ForgeApplyRefusedError
	if !errors.As(err, &refused) || refused.Reason != want {
		t.Errorf("error = %v, want the refusal %s", err, want)
	}
}

// What a desired rule leaves alone stays on the forge, so the guard must see it.
func TestPlanForgeApplyLockoutSeesUnmanagedFields(t *testing.T) {
	rule := liveRule("1", "all", domain.ForgeTargetAllBranches)
	rule.Rule.RequirePullRequest = to(true)
	in, live := applyFixture(rule)
	in.Desired.BranchRules = []domain.ForgeBranchRule{{Name: "all", Targets: []string{domain.ForgeTargetAllBranches}, BlockDeletion: to(true)}}
	if err := domain.CheckForgeLockout(in.Desired.BranchRules, in.Publish); err != nil {
		t.Fatalf("the desired rule alone locks out: %v", err)
	}
	_, err := domain.PlanForgeApply(in, live, applyCaps)
	wantRefusal(t, err, domain.ForgeApplyRefusedLockout)

	in.Desired.BranchRules[0].BypassActors = &[]domain.ForgeBypassActor{{Type: domain.ForgeActorApp, ID: "5"}}
	in.Publish.Identities = []domain.ForgeBypassActor{{Type: domain.ForgeActorApp, ID: "5"}}
	if _, err := domain.PlanForgeApply(in, live, applyCaps); err != nil {
		t.Errorf("a rule that lets Combine through = %v", err)
	}
}

// A new default branch moves every rule on ~DEFAULT_BRANCH, also those of parents.
func TestPlanForgeApplyLockoutOfNewDefaultBranch(t *testing.T) {
	rule := liveRule("1", "org", domain.ForgeTargetDefaultBranch)
	rule.Ownership, rule.Rule.RequirePullRequest = domain.ForgeRuleInherited, to(true)
	in, live := applyFixture(rule)
	in.Publish.AllowTrunkPush = true
	in.Desired.Settings = &domain.ForgeRepoSettings{Description: to("x")}
	live.Settings.Description = to("")
	if _, err := domain.PlanForgeApply(in, live, applyCaps); err != nil {
		t.Errorf("a plan that doesn't touch the rule = %v", err)
	}
	in.Desired.Settings.DefaultBranch = to("next")
	_, err := domain.PlanForgeApply(in, live, applyCaps)
	wantRefusal(t, err, domain.ForgeApplyRefusedLockout)

	live.Rules, live.Unknown = nil, []string{domain.ForgeBranchRulesField}
	_, err = domain.PlanForgeApply(in, live, applyCaps)
	wantRefusal(t, err, domain.ForgeApplyRefusedUnreadable)
}

func TestPlanForgeApplyRefusals(t *testing.T) {
	desired := []domain.ForgeBranchRule{{Name: "a", Targets: []string{"x"}, LinearHistory: to(true)}}
	for name, c := range map[string]struct {
		change func(*domain.ForgeApplyInputs, *domain.ForgeLiveState, *domain.ForgeCapabilities)
		want   domain.ForgeApplyRefusal
	}{
		"no revision": {func(in *domain.ForgeApplyInputs, _ *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			in.Revision = 0
		}, domain.ForgeApplyRefusedRevision},
		"no identity": {func(_ *domain.ForgeApplyInputs, l *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			l.Upstream.RepoID = ""
		}, domain.ForgeApplyRefusedUnreadable},
		"renamed": {func(_ *domain.ForgeApplyInputs, l *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			l.Upstream.Ref.Name = "new"
		}, domain.ForgeApplyRefusedDrift},
		"no ID": {func(_ *domain.ForgeApplyInputs, l *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			l.Rules = []domain.ForgeLiveRule{liveRule("", "b")}
		}, domain.ForgeApplyRefusedOwnership},
		"same ID": {func(_ *domain.ForgeApplyInputs, l *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			l.Rules = []domain.ForgeLiveRule{liveRule("1", "b"), liveRule("1", "c")}
		}, domain.ForgeApplyRefusedOwnership},
		"desired names": {func(in *domain.ForgeApplyInputs, _ *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			in.Desired.BranchRules = append(slices.Clone(desired), domain.ForgeBranchRule{Name: "A", Targets: []string{"x"}})
		}, domain.ForgeApplyRefusedCollision},
		"invalid": {func(in *domain.ForgeApplyInputs, _ *domain.ForgeLiveState, _ *domain.ForgeCapabilities) {
			in.Desired.BranchRules = []domain.ForgeBranchRule{{Name: "a"}}
		}, domain.ForgeApplyRefusedInvalid},
		"read-only forge": {func(_ *domain.ForgeApplyInputs, _ *domain.ForgeLiveState, c *domain.ForgeCapabilities) {
			c.WriteBranchRules = false
		}, domain.ForgeApplyRefusedUnsupported},
		"missing field": {func(_ *domain.ForgeApplyInputs, _ *domain.ForgeLiveState, c *domain.ForgeCapabilities) {
			c.BranchRuleFields = []string{domain.ForgeRuleTargets}
		}, domain.ForgeApplyRefusedUnsupported},
	} {
		t.Run(name, func(t *testing.T) {
			in, live := applyFixture()
			in.Desired.BranchRules = desired
			caps := applyCaps
			if _, err := domain.PlanForgeApply(in, live, caps); err != nil {
				t.Fatal(err)
			}
			c.change(&in, &live, &caps)
			_, err := domain.PlanForgeApply(in, live, caps)
			wantRefusal(t, err, c.want)
			if c.want == domain.ForgeApplyRefusedUnsupported && !errors.Is(err, domain.ErrUnsupported) {
				t.Errorf("error = %v, want ErrUnsupported", err)
			}
		})
	}
}

func TestPlanForgeApplyKeepsItsArguments(t *testing.T) {
	build := func() (domain.ForgeApplyInputs, domain.ForgeLiveState) {
		in, live := applyFixture(liveRule("2", "b", "y", "x"), liveRule("1", "a", "z"))
		in.Desired = domain.ForgeDesiredSettings{
			Settings:    &domain.ForgeRepoSettings{Topics: &[]string{"z", "y"}},
			BranchRules: []domain.ForgeBranchRule{{Name: "c", Targets: []string{"2", "1"}}, {Name: "b", Targets: []string{"y", "q"}}},
		}
		return in, live
	}
	in, live := build()
	if _, err := domain.PlanForgeApply(in, live, applyCaps); err != nil {
		t.Fatal(err)
	}
	if wantIn, wantLive := build(); !reflect.DeepEqual(in, wantIn) || !reflect.DeepEqual(live, wantLive) {
		t.Errorf("the arguments changed: %+v, %+v", in, live)
	}
}

// Order and the time of reading are no drift; nil and empty are different.
func TestForgeLiveFingerprint(t *testing.T) {
	print := func(change func(*domain.ForgeLiveState)) string {
		_, live := applyFixture(liveRule("1", "a", "x", "y"), liveRule("2", "b"))
		change(&live)
		got, err := live.Fingerprint()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	base := print(func(*domain.ForgeLiveState) {})
	for name, change := range map[string]func(*domain.ForgeLiveState){
		"time":  func(l *domain.ForgeLiveState) { l.FetchedAt = time.Now() },
		"order": func(l *domain.ForgeLiveState) { slices.Reverse(l.Rules); slices.Reverse(*l.Settings.Topics) },
	} {
		if print(change) != base {
			t.Errorf("%s changes the fingerprint", name)
		}
	}
	empty := print(func(l *domain.ForgeLiveState) { l.Settings.Topics = &[]string{} })
	if unknown := print(func(l *domain.ForgeLiveState) { l.Settings.Topics = nil }); unknown == empty || empty == base {
		t.Error("unknown, empty and filled topics have the same fingerprint")
	}
	if print(func(l *domain.ForgeLiveState) { l.Settings.Topics = to([]string(nil)) }) != empty {
		t.Error("a nil list that is set isn't an empty list")
	}
}

// Applying is offline (hold #combine#323): only the domain and the fake have it. Whoever
// connects it removes this test, after everything in "Before writes go live" of
// docs/2026-12-30-forge-apply-design.md.
func TestForgeApplyIsOffline(t *testing.T) {
	const root = "../.."
	for _, dir := range []string{"cmd", "internal/app", "internal/infra", "internal/config"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if strings.HasPrefix(filepath.ToSlash(path), root+"/internal/infra/forge/") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, name := range []string{"NewForgeApplier", "PlanForgeApply", "WriteForgeOperation", "ForgeSettingsWriter"} {
				if strings.Contains(string(src), name) {
					t.Errorf("%s uses %s", path, name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
