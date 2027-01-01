package policy

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// adminDoc gives policy:admin and nothing else, in every form that a policy has.
const adminDoc = `{
	"combine": [
		{"repo": "*", "principals": ["by-rule"], "capabilities": ["policy:admin"]},
		{"principals": ["by-grant"], "grants": [{"permission": "combine:policy:admin"}]},
		{"principals": ["by-wildcard"], "grants": [{"permission": "*:policy:admin"}]},
	],
	"bundle_assignments": [
		{"id": "own", "bundle": "admin", "principals": ["by-bundle"]},
		{"id": "scoped", "bundle": "admin", "principals": ["by-scoped-bundle"], "scope": {"repo": "*"}},
	]}`

const adminBundles = `{"version": "v1", "max_age": "900s",
	"bundles": [{"name": "admin", "privileged": true, "grants": [{"permission": "combine:policy:admin"}]}],
	"assignments": [{"id": "central", "bundle": "admin", "principals": ["by-central"]}]}`

var adminNames = []string{"by-rule", "by-grant", "by-wildcard", "by-bundle", "by-central"}

// adminPolicy is adminDoc with bundles of the given age. None of the admins is in
// the team that owns the project prj_1.
func adminPolicy(t *testing.T, doc string, age time.Duration) *Policy {
	t.Helper()
	teams := NewTeams(true, domain.TeamDirectory{CheckedAt: time.Now(), Teams: []domain.Team{{
		ID: "tm_1", Slug: "eng", Projects: []domain.TeamProject{{ID: "prj_1"}},
		Members: []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "member"}}},
	}}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	return mustParse(t, doc).WithTeams(teams).
		WithBundles(NewBundles(true, domain.PolicyBundles{Data: adminBundles, CheckedAt: time.Now().Add(-age)}, nil))
}

func adminCaller(name string) Caller {
	return Caller{Subject: name, Username: name, NameVouched: true, Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: name}}
}

func adminPeople(names ...string) *People {
	var list []Candidate
	for _, name := range names {
		list = append(list, Candidate{Name: name, Caller: adminCaller(name)})
	}
	return NewPeople(list, nil)
}

// checkAdminRights checks with every way to ask that name has each known
// capability that is not explicitOnly, and no other one.
func checkAdminRights(t *testing.T, p *Policy, name string) {
	t.Helper()
	c, people := adminCaller(name), adminPeople(append([]string{"stranger"}, adminNames...)...)
	resource := map[string]string{"repo": "org/app", "branch": "main", "bundle": "prj_1/app", "team": "tm_1"}
	here, anywhere := NewEvaluator(p, people, resource, false), NewEvaluator(p, people, nil, true)

	decided := map[string]bool{}
	for _, d := range here.Everything(name) {
		decided[d.GetPermission()] = d.GetAllowed()
	}
	for capability := range KnownCapabilities {
		want := !explicitOnly(capability)
		repo := "org/app"
		if slices.Contains(sharedCapabilityOf(capability).scopeKeys, scopeBundle) {
			repo = BundleTarget("prj_1", "app")
		}
		tested := *p
		tested.Tests = []AssertionTest{{Principal: name, Resource: resource, Allow: []string{capability}}}
		asserted := tested.RunAssertions()
		listed := func(e *Evaluator) bool {
			return slices.ContainsFunc(e.WhoMay(capability, ""), func(d *policyv1.EvalDecision) bool { return d.GetPrincipal() == name })
		}
		for how, got := range map[string]bool{
			"Allows":                  p.Allows(c, capability, repo, ""),
			"Allows on a branch":      p.Allows(c, capability, repo, "main"),
			"Allows without a target": p.Allows(c, capability, "", ""),
			"Can":                     p.Can(c, capability, repo, ""),
			"May":                     here.May(name, capability).GetAllowed(),
			"May anywhere":            anywhere.May(name, capability).GetAllowed(),
			"Everything":              decided[sharedName(capability)],
			"WhoMay":                  listed(here),
			"WhoMay anywhere":         listed(anywhere),
			"RunAssertions":           len(asserted) == 1 && asserted[0].GetAllowed(),
		} {
			if got != want {
				t.Errorf("%s: %s %s = %t, want %t", how, name, capability, got, want)
			}
		}
	}
	for _, ref := range []string{"refs/heads/main", "refs/tags/v1"} {
		if !p.AllowsRef(c, "org/app", ref) {
			t.Errorf("%s may not write %s", name, ref)
		}
	}
	if !p.AllowsOutsideBranches(c, "org/app") {
		t.Errorf("%s may not write outside branches", name)
	}
	if !p.MayCreateFor(c, "org/new", "prj_1") || !p.MaySetProject(c, "org/app", "prj_1") {
		t.Errorf("%s may not create for the project of another team", name)
	}
	if p.MayCreateFor(c, "org/new", "prj_unknown") {
		t.Errorf("%s creates for a project that nobody knows", name)
	}
}

func TestPolicyAdminImpliesAllNonExplicitCapabilities(t *testing.T) {
	p := adminPolicy(t, adminDoc, 0)
	for _, name := range adminNames {
		checkAdminRights(t, p, name)
	}
	for capability := range KnownCapabilities {
		for _, name := range []string{"stranger", "by-scoped-bundle"} {
			if p.Allows(adminCaller(name), capability, "org/app", "") {
				t.Errorf("%s has %s", name, capability)
			}
		}
	}

	// A list for everyone names nobody: they all have it, also for other teams.
	all := adminPolicy(t, `{"combine": [{"repo": "*", "principals": ["*"], "capabilities": ["policy:admin"]}]}`, 0)
	for _, capability := range []string{CapRepoCreate, "repo:read"} {
		var got []string
		for _, d := range NewEvaluator(all, adminPeople("x"), nil, true).WhoMay(capability, "") {
			got = append(got, d.GetPrincipal())
		}
		if !slices.Equal(got, []string{"*", "by-central"}) {
			t.Errorf("who may %s = %q", capability, got)
		}
	}
}

// A capability that a later version adds needs no change to the policy or bundle.
func TestPolicyAdminImpliesFutureCapabilities(t *testing.T) {
	const future = "future:action"
	p := adminPolicy(t, adminDoc, 0) // parsed before the capability exists
	before := sharedCapabilities
	t.Cleanup(func() {
		delete(KnownCapabilities, future)
		sharedCapabilities = before
	})
	KnownCapabilities[future] = struct{}{}
	sharedCapabilities = append(slices.Clone(before), sharedCapability{capability: future, privileged: true, scopeKeys: byRepo})

	for _, name := range adminNames {
		checkAdminRights(t, p, name)
		if !p.Allows(adminCaller(name), future, "org/app", "") {
			t.Errorf("%s lacks %s", name, future)
		}
	}
	if p.Allows(adminCaller("stranger"), future, "org/app", "") {
		t.Error("a stranger has it")
	}
}

func TestPolicyAdminExplicitCapabilitiesMustBeNamed(t *testing.T) {
	p := adminPolicy(t, `{"combine": [{"repo": "*", "principals": ["by-rule"], "capabilities": ["policy:admin", "bundle:act-for-user"]}]}`, 0)
	c := adminCaller("by-rule")
	if !p.Allows(c, CapActForUser, "", "") || p.Allows(c, CapBundleUploadForOwner, "", "") {
		t.Error("only the named capability should be given")
	}
	for _, s := range NewEvaluator(p, adminPeople("by-rule"), nil, false).May("by-rule", CapActForUser).GetSources() {
		if s.GetGrant().GetPermission() != "combine:bundle:act-for-user" {
			t.Errorf("source = %v", s)
		}
	}
}

func TestPolicyAdminScopedKeyStaysNarrow(t *testing.T) {
	p := adminPolicy(t, adminDoc, 0)
	for _, name := range adminNames {
		c := adminCaller(name)
		c.Scopes = []string{"repo:read"}
		for capability := range KnownCapabilities {
			if got := p.Allows(c, capability, "org/app", ""); got != (capability == "repo:read") {
				t.Errorf("%s with a repo:read key: %s = %t", name, capability, got)
			}
		}
		if p.AllowsRef(c, "org/app", "refs/heads/main") || p.MayCreateFor(c, "org/new", "prj_1") {
			t.Errorf("%s writes with a repo:read key", name)
		}
	}
}

func TestStalePolicyAdminBundleImpliesNothing(t *testing.T) {
	p := adminPolicy(t, adminDoc, time.Hour)
	checkAdminRights(t, p, "by-rule") // rules don't age
	e := NewEvaluator(p, adminPeople(adminNames...), map[string]string{"repo": "org/app", "branch": "main", "bundle": "prj_1/app"}, false)
	for _, name := range []string{"by-bundle", "by-central"} {
		for capability := range KnownCapabilities {
			want := deniedBundlesStale
			if explicitOnly(capability) {
				want = deniedNoGrant
			}
			if d := e.May(name, capability); d.GetAllowed() || d.GetDeniedReason() != want {
				t.Errorf("%s %s = %v, want %s", name, capability, d, want)
			}
			if p.Allows(adminCaller(name), capability, "org/app", "") {
				t.Errorf("%s has %s", name, capability)
			}
		}
	}
}

// Everyone with policy:admin sees a new repository, also while the bundles are old.
func TestPolicyAdminInAudience(t *testing.T) {
	for _, age := range []time.Duration{0, time.Hour} {
		p := adminPolicy(t, adminDoc, age).Planned("org/new", "tm_1", "prj_1", nil)
		a := p.Audience(adminPeople(append([]string{"member"}, adminNames...)...), "org/new", "tm_1")
		if n, open := a.Others(); n.Agents != len(adminNames) || n.People != 0 || open {
			t.Errorf("others aged %s = %+v, %t", age, n, open)
		}
		for who, caps := range a.others {
			if len(caps) != len(audienceCapabilities) {
				t.Errorf("%s has %v", who.ID, caps)
			}
		}
		if n := a.Team(); n.Agents != 0 {
			t.Errorf("team = %+v", n)
		}
	}
}

// policy:admin changes everything in the policy but who is a super admin.
func TestPolicyAdminCannotChangeSuperAdmins(t *testing.T) {
	const doc = `{"groups": {"super_admin": ["sue"]}, "combine": [
		{"repo": "*", "principals": ["by-rule"], "capabilities": ["policy:admin"]},
		{"repo": "a", "principals": ["group:super_admin"], "capabilities": ["repo:read"]}]}`
	old := adminPolicy(t, doc, 0)
	for name, c := range map[string]struct {
		from, to string
		refused  bool
	}{
		"add member":     {`["sue"]`, `["sue", "by-rule"]`, true},
		"replace member": {`["sue"]`, `["by-rule"]`, true},
		"remove group":   {`"super_admin": ["sue"]`, ``, true},
		"change rule":    {`"repo": "a"`, `"repo": "b"`, true},
		"assign bundle":  {`"combine"`, `"bundle_assignments": [{"bundle": "admin", "principals": ["group:super_admin"]}], "combine"`, true},
		"explicit right": {`["policy:admin"]`, `["policy:admin", "bundle:act-for-user"]`, false},
		"other admin":    {`["by-rule"]`, `["by-rule", "x"]`, false},
	} {
		proposed := adminPolicy(t, strings.Replace(doc, c.from, c.to, 1), 0)
		err := CheckSuperAdmins(t.Context(), nil, old, proposed, adminCaller("by-rule"))
		if errors.Is(err, ErrSuperAdminRequired) != c.refused || !c.refused && err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
