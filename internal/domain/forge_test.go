package domain

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestValidateForgeDesired(t *testing.T) {
	good := ForgeDesiredSettings{
		Settings: &ForgeRepoSettings{Topics: ptr([]string{"b", "a"}), MergeMethods: ptr([]MergeMethod{MergeMethodRebase, MergeMethodMerge})},
		BranchRules: []ForgeBranchRule{
			{Name: "z", Targets: []string{"release/*", "!release/old"}, BypassActors: ptr([]ForgeBypassActor{{Type: ForgeActorApp, ID: "1"}})},
			{Name: "a", Targets: []string{ForgeTargetDefaultBranch}, RequiredStatusChecks: ptr([]string{"y", "x"})},
		},
	}
	if err := ValidateForgeDesired(&good); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(*good.Settings.Topics, []string{"a", "b"}) {
		t.Errorf("topics not sorted: %v", *good.Settings.Topics)
	}
	if good.BranchRules[0].Name != "a" || (*good.BranchRules[1].BypassActors)[0].Mode != ForgeBypassModeAlways {
		t.Errorf("rules not normalized: %+v", good.BranchRules)
	}

	bad := map[string]ForgeDesiredSettings{
		"empty default branch": {Settings: &ForgeRepoSettings{DefaultBranch: ptr(" ")}},
		"no merge method":      {Settings: &ForgeRepoSettings{MergeMethods: ptr([]MergeMethod{})}},
		"bad merge method":     {Settings: &ForgeRepoSettings{MergeMethods: ptr([]MergeMethod{"fast-forward"})}},
		"unknown set":          {Settings: &ForgeRepoSettings{Unknown: []string{"topics"}}},
		"duplicate topic":      {Settings: &ForgeRepoSettings{Topics: ptr([]string{"a", "a"})}},
		"no name":              {BranchRules: []ForgeBranchRule{{Targets: []string{"main"}}}},
		"no targets":           {BranchRules: []ForgeBranchRule{{Name: "x"}}},
		"bad special":          {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"~TRUNK"}}}},
		"duplicate rule":       {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"a"}}, {Name: "x", Targets: []string{"b"}}}},
		"approvals":            {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"a"}, RequiredApprovals: ptr(11)}}},
		"actor type":           {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"a"}, BypassActors: ptr([]ForgeBypassActor{{Type: "robot", ID: "1"}})}}},
		"actor mode":           {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"a"}, BypassActors: ptr([]ForgeBypassActor{{Type: "app", ID: "1", Mode: "never"}})}}},
		"unmodeled set":        {BranchRules: []ForgeBranchRule{{Name: "x", Targets: []string{"a"}, Unmodeled: []string{"github:update"}}}},
	}
	for name, d := range bad {
		if err := ValidateForgeDesired(&d); !errors.Is(err, ErrInvalidForgeSettings) {
			t.Errorf("%s: err = %v, want ErrInvalidForgeSettings", name, err)
		}
	}
}

func TestDiffForge(t *testing.T) {
	live := ForgeState{
		Settings: ForgeRepoSettings{
			Description: ptr("live"), Topics: ptr([]string{"b", "a"}),
			Unknown: []string{ForgeFieldMergeMethods},
		},
		BranchRules: []ForgeBranchRule{
			{Name: "trunk", Targets: []string{"main"}, RequirePullRequest: ptr(true), Unknown: []string{ForgeRuleBypassActors}},
			{Name: "old", Targets: []string{"x"}},
		},
	}
	desired := ForgeDesiredSettings{
		Settings: &ForgeRepoSettings{Description: ptr("wanted"), Topics: ptr([]string{"a", "b"}), MergeMethods: ptr([]MergeMethod{MergeMethodMerge})},
		BranchRules: []ForgeBranchRule{
			{Name: "trunk", Targets: []string{"main"}, RequirePullRequest: ptr(true), BypassActors: ptr([]ForgeBypassActor{})},
			{Name: "new", Targets: []string{"y"}},
		},
	}
	d := DiffForge(desired, live)
	got := map[string]string{}
	for _, e := range d.Entries {
		got[e.Path] = e.Status
	}
	want := map[string]string{
		"settings.description":                     ForgeDiffDiffers,
		"settings.topics":                          ForgeDiffMatch,
		"settings.merge_methods":                   ForgeDiffUnknown,
		"branch_rules[trunk].targets":              ForgeDiffMatch,
		"branch_rules[trunk].require_pull_request": ForgeDiffMatch,
		"branch_rules[trunk].bypass_actors":        ForgeDiffUnknown,
		"branch_rules[new]":                        ForgeDiffMissing,
		"branch_rules[old]":                        ForgeDiffExtra,
	}
	if !reflect.DeepEqual(got, want) || d.Drifted != 3 || d.Unknown != 2 {
		t.Errorf("diff = %v (drifted %d, unknown %d), want %v", got, d.Drifted, d.Unknown, want)
	}

	// Unmanaged rules are not compared; unreadable rules are unknown.
	if d := DiffForge(ForgeDesiredSettings{}, live); len(d.Entries) != 0 {
		t.Errorf("unmanaged diff = %+v", d.Entries)
	}
	live.Unknown = []string{ForgeBranchRulesField}
	if d := DiffForge(ForgeDesiredSettings{BranchRules: desired.BranchRules}, live); d.Unknown != 2 || d.Drifted != 0 {
		t.Errorf("diff with unreadable rules = %+v", d)
	}
}

func TestCheckForgeLockout(t *testing.T) {
	combine := ForgeBypassActor{Type: ForgeActorApp, ID: "42"}
	target := ForgePublishTarget{DefaultBranch: "main", Trunks: []string{"stable"}, AllowTrunkPush: true, Identities: []ForgeBypassActor{combine}}
	rule := func(targets ...string) ForgeBranchRule {
		return ForgeBranchRule{Name: "r", Targets: targets, RequirePullRequest: ptr(true)}
	}
	withBypass := func(r ForgeBranchRule, a ForgeBypassActor) ForgeBranchRule {
		r.BypassActors = &[]ForgeBypassActor{a}
		return r
	}
	cases := []struct {
		name   string
		rule   ForgeBranchRule
		target ForgePublishTarget
		locked bool
	}{
		{"default branch", rule(ForgeTargetDefaultBranch), target, true},
		{"trunk by name", rule("main"), target, true},
		{"public branch", rule("stable"), target, true},
		{"pattern over trunk", rule("ma*"), target, true},
		{"excluded trunk", rule("ma*", "!main"), target, false},
		{"other branch", rule("release/*"), target, false},
		{"all branches", rule(ForgeTargetAllBranches), ForgePublishTarget{DefaultBranch: "main", Identities: target.Identities}, true},
		{"feature glob", rule("feat/**"), ForgePublishTarget{}, true},
		{"bypassed", withBypass(rule("main"), combine), target, false},
		{"bypass by PR only", withBypass(rule("main"), ForgeBypassActor{Type: "app", ID: "42", Mode: ForgeBypassModePROnly}), target, true},
		{"other actor", withBypass(rule("main"), ForgeBypassActor{Type: "app", ID: "7"}), target, true},
		{"no trunk push", rule("main"), ForgePublishTarget{DefaultBranch: "main"}, false},
		{"unknown default branch", rule(ForgeTargetDefaultBranch), ForgePublishTarget{Trunks: []string{"main", "master"}, AllowTrunkPush: true, Identities: target.Identities}, true},
		{"only deletion", ForgeBranchRule{Name: "r", Targets: []string{"main"}, BlockDeletion: ptr(true), LinearHistory: ptr(true)}, target, false},
		{"force push trunk", ForgeBranchRule{Name: "r", Targets: []string{"main"}, BlockForcePush: ptr(true)}, target, false},
		{"force push trunk allowed", ForgeBranchRule{Name: "r", Targets: []string{"main"}, BlockForcePush: ptr(true)}, ForgePublishTarget{DefaultBranch: "main", AllowTrunkPush: true, AllowTrunkForcePush: true}, true},
		{"status checks", ForgeBranchRule{Name: "r", Targets: []string{"main"}, RequiredStatusChecks: ptr([]string{"ci"})}, target, true},
	}
	for _, tc := range cases {
		err := CheckForgeLockout([]ForgeBranchRule{tc.rule}, tc.target)
		if locked := errors.Is(err, ErrForgeLockout); locked != tc.locked {
			t.Errorf("%s: err = %v, want locked=%t", tc.name, err, tc.locked)
		}
	}
	err := CheckForgeLockout([]ForgeBranchRule{rule("main")}, ForgePublishTarget{DefaultBranch: "main", AllowTrunkPush: true})
	if err == nil || !strings.Contains(err.Error(), "forge_publish_identity") {
		t.Errorf("without identities: %v", err)
	}
}

func TestParseForgePublishIdentities(t *testing.T) {
	ids, err := ParseForgePublishIdentities(" app:1, Acme=user:2 ,")
	if err != nil {
		t.Fatal(err)
	}
	if got := ForgePublishIdentitiesFor(ids, "ACME"); !reflect.DeepEqual(got, []ForgeBypassActor{{Type: "user", ID: "2"}}) {
		t.Errorf("acme = %v", got)
	}
	if got := ForgePublishIdentitiesFor(ids, "other"); !reflect.DeepEqual(got, []ForgeBypassActor{{Type: "app", ID: "1"}}) {
		t.Errorf("other = %v", got)
	}
	for _, bad := range []string{"app", "robot:1", "app:", "=app:1"} {
		if _, err := ParseForgePublishIdentities(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTrunkBypassChanges(t *testing.T) {
	target := ForgePublishTarget{DefaultBranch: "main", Trunks: []string{"stable"}}
	app := ForgeBypassActor{Type: ForgeActorApp, ID: "42"}
	rule := func(name string, bypass *[]ForgeBypassActor, targets ...string) ForgeBranchRule {
		return ForgeBranchRule{Name: name, Targets: targets, RequirePullRequest: ptr(true), BypassActors: bypass}
	}
	list := func(a ...ForgeBypassActor) *[]ForgeBypassActor { return &a }
	cases := []struct {
		name       string
		prev, next []ForgeBranchRule
		want       []string
	}{
		{"no bypass list", nil, []ForgeBranchRule{rule("t", nil, ForgeTargetDefaultBranch)}, nil},
		{"new trunk bypass", nil, []ForgeBranchRule{rule("t", list(app), ForgeTargetDefaultBranch)}, []string{"t"}},
		{"unset to empty", []ForgeBranchRule{rule("t", nil, "main")}, []ForgeBranchRule{rule("t", list(), "main")}, []string{"t"}},
		{"unchanged", []ForgeBranchRule{rule("t", list(app), "main")}, []ForgeBranchRule{rule("t", list(ForgeBypassActor{Type: "app", ID: "42", Mode: "always"}), ForgeTargetDefaultBranch)}, nil},
		{"removed actor", []ForgeBranchRule{rule("t", list(app), "main")}, []ForgeBranchRule{rule("t", list(), "main")}, []string{"t"}},
		{"mode changed", []ForgeBranchRule{rule("t", list(app), "main")}, []ForgeBranchRule{rule("t", list(ForgeBypassActor{Type: "app", ID: "42", Mode: ForgeBypassModePROnly}), "main")}, []string{"t"}},
		{"public branch", nil, []ForgeBranchRule{rule("s", list(app), "st*")}, []string{"s"}},
		{"retargeted onto trunk", []ForgeBranchRule{rule("t", list(app), "release/*")}, []ForgeBranchRule{rule("t", list(app), "main")}, []string{"t"}},
		{"not a trunk", nil, []ForgeBranchRule{rule("r", list(app), "release/*")}, nil},
		{"trunk excluded", nil, []ForgeBranchRule{rule("r", list(app), "*", "!main", "!stable")}, nil},
		{"rule removed", []ForgeBranchRule{rule("t", list(app), "main")}, nil, nil},
	}
	for _, tc := range cases {
		if got := TrunkBypassChanges(tc.prev, tc.next, target); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	// With the default branch unknown, the fallback trunks stand for it.
	unknown := ForgePublishTarget{Trunks: []string{"main", "master"}}
	if got := TrunkBypassChanges(nil, []ForgeBranchRule{rule("t", list(app), ForgeTargetDefaultBranch)}, unknown); !reflect.DeepEqual(got, []string{"t"}) {
		t.Errorf("unknown default branch: got %v", got)
	}
}
