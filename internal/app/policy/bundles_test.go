package policy

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const testBundles = `{"version": "v1", "max_age": "900s", "bundles": [
	{"name": "reader", "grants": [{"permission": "*:*:read"}]},
	{"name": "writer", "grants": [{"permission": "*:repo:write"}, {"permission": "flow:item:write"}, {"permission": "combine:key:manage"}]},
	{"name": "protos", "grants": [{"permission": "combine:repo:read", "scope": {"repo": "proto*"}}]},
	{"name": "features", "grants": [{"permission": "combine:repo:write", "scope": {"branch": "feat/*"}}, {"permission": "combine:issue:write", "scope": {"branch": "feat/*"}}]},
	{"name": "admins", "privileged": true, "grants": [{"permission": "*:policy:admin"}, {"permission": "combine:repo:admin"}]},
	{"name": "bad", "grants": [
		{"permission": "combine:bundle:read", "scope": {"bundle": "prj_1/*"}},
		{"permission": "combine:bundle:act-for-user"},
		{"permission": "*:bundle:upload-for-owner"},
		{"permission": "combine:bundle:act-for-user", "scope": {"repo": "*"}},
		{"permission": "*"}, {"permission": "repo:write"}, {"permission": "combine:repo:*"},
		{"permission": "combine:gone:read"}, {"permission": "combine:repo:read", "scope": {"repo": "[a"}},
		{"permission": "combine:pr:read"}]},
	{"name": "wild", "grants": [{"permission": "*:*:act-for-user"}, {"permission": "*:*:upload-for-owner"}, {"permission": "combine:*:admin"}]}
], "assignments": [
	{"id": "eng-reads", "bundle": "reader", "principals": ["team:eng"]},
	{"id": "role-admins", "bundle": "admins", "principals": ["boss"], "description": "Role policy-admin"},
	{"id": "bad", "bundle": "bad", "principals": ["eve"]},
	{"id": "wild", "bundle": "wild", "principals": ["wendy"]},
	{"id": "nobody", "bundle": "reader", "principals": ["role:x", "group:x", "group:readers"]},
	{"id": "gone", "bundle": "gone", "principals": ["eve"]}
]}`

func bundlesAged(age time.Duration) *Bundles {
	return NewBundles(true, domain.PolicyBundles{Data: testBundles, CheckedAt: time.Now().Add(-age)}, nil)
}

func mustParse(t *testing.T, doc string) *Policy {
	t.Helper()
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBundleGrants(t *testing.T) {
	teams := NewTeams(true, domain.TeamDirectory{CheckedAt: time.Now(), Teams: []domain.Team{
		{Slug: "eng", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: "agent", ID: "bot"}}}},
	}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	p := mustParse(t, `{
		"groups": {"writers": ["wes"], "readers": ["rita"]},
		"combine": [{"repo": "own", "principals": ["wes"], "capabilities": ["repo:read"]}],
		"bundle_assignments": [
			{"id": "w", "bundle": "writer", "principals": ["group:writers"], "scope": {"repo": "flow*"}},
			{"bundle": "protos", "principals": ["pat"], "scope": {"repo": "*-api"}},
			{"bundle": "features", "principals": ["fay"]},
			{"bundle": "admins", "principals": ["sam"], "scope": {"repo": "*"}},
			{"bundle": "nope", "principals": ["pat"]}
		]}`).WithTeams(teams)

	for _, c := range []struct {
		who, capability, repo, branch string
		want, wantStale               bool // allowed with a fresh and with a stale copy
	}{
		// Hive's central assignment to a team, on ordinary reads only.
		{"bot", "repo:read", "any", "", true, true},
		{"bot", "issue:read", "any", "", true, true},
		{"bot", "repo:write", "any", "", false, false},
		{"bot", CapPolicyRead, "", "", false, false},
		{"bot", CapBundleRead, "bundle:p/a", "", false, false},
		// To a person; the privileged grant stops with age.
		{"boss", CapPolicyAdmin, "", "", true, false},
		{"boss", "repo:admin", "any", "", true, true},
		// It includes every other right, and they stop with it.
		{"boss", CapPolicyRead, "", "", true, false},
		{"boss", CapBundleRead, "bundle:p/a", "", true, false},
		{"boss", CapActForUser, "", "", false, false},
		// Combine's own, with a scope that the permission must support.
		{"wes", "repo:write", "flow-api", "", true, true},
		{"wes", "repo:write", "proto", "", false, false},
		{"wes", "repo:write", "", "", false, false},
		{"wes", "key:manage", "", "", false, false},
		{"wes", "repo:read", "own", "", true, true},
		// Both scopes apply.
		{"pat", "repo:read", "proto-api", "", true, true},
		{"pat", "repo:read", "proto", "", false, false},
		{"pat", "repo:read", "flow-api", "", false, false},
		{"fay", "repo:write", "any", "feat/x", true, true},
		{"fay", "repo:write", "any", "master", false, false},
		{"fay", "issue:write", "any", "", false, false},
		// A scope on the assignment takes only the privileged grant away.
		{"sam", CapPolicyAdmin, "", "", false, false},
		{"sam", "repo:admin", "any", "", true, true},
		// Refused entries do not spoil the rest of the bundle.
		{"eve", CapBundleRead, "bundle:prj_1/a", "", false, false},
		{"eve", CapActForUser, "", "", false, false},
		{"eve", CapBundleUploadForOwner, "", "", false, false},
		{"eve", "repo:write", "any", "", false, false},
		{"eve", "repo:read", "any", "", false, false},
		{"eve", "pr:read", "any", "", true, true},
		// Wildcards never give privileged or explicit-only permissions.
		{"wendy", CapActForUser, "", "", false, false},
		{"wendy", CapBundleUploadForOwner, "", "", false, false},
		{"wendy", CapPolicyAdmin, "", "", false, false},
		{"wendy", "repo:admin", "any", "", true, true},
		// Roles and groups in Hive's assignments match nobody.
		{"role:x", "repo:read", "any", "", false, false},
		{"rita", "repo:read", "any", "", false, false},
	} {
		caller := Caller{Subject: c.who, Username: c.who, NameVouched: true, Principal: domain.Principal{Kind: "agent", ID: c.who}}
		for age, want := range map[time.Duration]bool{0: c.want, time.Hour: c.wantStale, -time.Hour: c.wantStale} {
			pol := p.WithBundles(bundlesAged(age))
			if got := pol.Allows(caller, c.capability, c.repo, c.branch); got != want {
				t.Errorf("%s %s on %q %q with a copy aged %s = %t, want %t", c.who, c.capability, c.repo, c.branch, age, got, want)
			}
			if d := pol.BundleGrants(caller, c.capability, c.repo, c.branch); d.Stale != (c.want && !want) {
				t.Errorf("%s %s aged %s: stale = %t", c.who, c.capability, age, d.Stale)
			}
		}
		// Without a copy only the rules count.
		for name, b := range map[string]*Bundles{
			"none": nil, "never fetched": NewBundles(true, domain.PolicyBundles{}, nil),
			"Hive off": NewBundles(false, domain.PolicyBundles{Data: testBundles, CheckedAt: time.Now()}, nil),
			"corrupt":  NewBundles(true, domain.PolicyBundles{Data: "{", CheckedAt: time.Now()}, nil),
		} {
			if got := p.WithBundles(b).Allows(caller, c.capability, c.repo, c.branch); got != (c.repo == "own") {
				t.Errorf("%s: %s %s on %q = %t", name, c.who, c.capability, c.repo, got)
			}
		}
	}

	// Token scopes still narrow what a bundle gives.
	if p.WithBundles(bundlesAged(0)).Allows(Caller{Subject: "boss", Scopes: []string{"repo:read"}}, CapPolicyAdmin, "", "") {
		t.Error("a scoped key may use a permission outside its scopes")
	}
}

func TestBundleSources(t *testing.T) {
	p := mustParse(t, `{"bundle_assignments": [
		{"id": "w", "bundle": "writer", "principals": ["x", "boss"], "scope": {"repo": "flow*"}},
		{"bundle": "features", "principals": ["*"]},
		{"bundle": "admins", "principals": ["boss"]}
	]}`).WithBundles(bundlesAged(0))
	boss := Caller{Subject: "boss"}

	got := p.BundleGrants(boss, "repo:write", "flow", "feat/x").Sources
	// The last two are policy:admin, which includes it.
	if len(got) != 4 || got[2].GetGrant().GetPermission() != "*:policy:admin" || got[3].GetBundleAssignment() != "hive:role-admins" {
		t.Fatalf("sources = %v", got)
	}
	if s := got[0]; s.GetKind() != "bundle" || s.GetBundle() != "writer" || s.GetBundleAssignment() != "w" || s.GetMatchedPrincipal() != "boss" ||
		s.GetGrant().GetPermission() != "*:repo:write" || s.GetAssignmentScope()["repo"] != "flow*" {
		t.Errorf("own assignment = %v", s)
	}
	if s := got[1]; s.GetBundleAssignment() != "bundle_assignments[1]" || s.GetMatchedPrincipal() != "*" ||
		s.GetGrant().GetScope()["branch"] != "feat/*" || len(s.GetAssignmentScope()) != 0 {
		t.Errorf("assignment without an ID = %v", s)
	}
	got = p.BundleGrants(boss, CapPolicyAdmin, "", "").Sources
	if len(got) != 2 || got[0].GetBundleAssignment() != "bundle_assignments[2]" || got[1].GetBundleAssignment() != "hive:role-admins" {
		t.Errorf("central assignment = %v", got)
	}
}

func TestBundlesVersionAndProblems(t *testing.T) {
	b := bundlesAged(0)
	if b.Version() != "v1" || bundlesAged(time.Hour).Version() != "v1" || NewBundles(false, b.cache, nil).Version() != "" || (*Bundles)(nil).Version() != "" {
		t.Error("wrong version")
	}
	// Unchanged data is not parsed again, but its age is taken over.
	if again := NewBundles(true, domain.PolicyBundles{Data: testBundles, CheckedAt: time.Now().Add(-time.Hour)}, b); again.State() != BundlesStale || again.bundles["bad"] != b.bundles["bad"] {
		t.Errorf("reused copy = %+v", again)
	}
	problems := strings.Join(b.Problems(), "\n")
	for _, want := range []string{
		`"combine:bundle:read": a privileged permission must not have a scope`,
		`"combine:bundle:act-for-user": only a rule`, `"*:bundle:upload-for-owner": only a rule`,
		`grant "*"`, `grant "repo:write"`, `"combine:repo:*"`, `"combine:gone:read": unknown`, `invalid pattern "[a"`,
		`unknown bundle "gone"`, `"role:x" matches nobody`, `"group:readers" matches nobody`,
	} {
		if !strings.Contains(problems, want) {
			t.Errorf("no problem with %s in\n%s", want, problems)
		}
	}
	if n := len(b.Problems()); n != 13 {
		t.Errorf("%d problems:\n%s", n, problems)
	}

	for name, doc := range map[string]string{
		"not JSON": "<html>", "empty": "{}", "no version": `{"max_age": "900s"}`, "no max_age": `{"version": "v"}`,
		"zero max_age": `{"version": "v", "max_age": "0s"}`, "negative max_age": `{"version": "v", "max_age": "-1s"}`,
		"unnamed bundle":   `{"version": "v", "max_age": "1s", "bundles": [{}]}`,
		"duplicate bundle": `{"version": "v", "max_age": "1s", "bundles": [{"name": "a"}, {"name": "a"}]}`,
		"no id":            `{"version": "v", "max_age": "1s", "assignments": [{"bundle": "a"}]}`,
		"duplicate id":     `{"version": "v", "max_age": "1s", "assignments": [{"id": "a"}, {"id": "a"}]}`,
	} {
		if _, err := ParseBundles([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseBundles([]byte(`{"version": "v", "max_age": "1s", "later": 1}`)); err != nil {
		t.Errorf("no bundles: %v", err)
	}
}

func TestBundleAssignmentsDocument(t *testing.T) {
	const doc = `{"groups":{},"combine":[],"bundle_assignments":[{"id":"a","bundle":"reader","principals":["x"],"scope":{"repo":"flow*"},"description":"d"}]}`
	p := mustParse(t, doc)
	for name, q := range map[string]*Policy{"parsed": p, "clone": p.Clone()} {
		if data, err := q.Canonical(); err != nil || string(data) != doc {
			t.Errorf("%s = %s, %v", name, data, err)
		}
	}
	p.Clone().BundleAssignments[0].Scope["repo"] = "changed"
	if a := p.Shared().GetBundleAssignments(); len(a) != 1 || a[0].GetId() != "a" || a[0].GetScope()["repo"] != "flow*" || a[0].GetDescription() != "d" {
		t.Errorf("shared = %v", a)
	}
	// Policies without assignments keep their stored form.
	if data, _ := (&Policy{}).Canonical(); strings.Contains(string(data), "bundle") {
		t.Errorf("empty policy = %s", data)
	}
	if !p.Mentions("x") || !p.WithBundles(bundlesAged(0)).Mentions("boss") || p.Mentions("boss") {
		t.Error("wrong mentions")
	}

	for _, bad := range []string{
		`{"principals": ["x"]}`, `{"bundle": "a"}`, `{"bundle": "a", "principals": [" "]}`, `{"bundle": "a", "principals": ["team:"]}`,
		`{"bundle": "a", "principals": ["x"], "scope": {"project": "p"}}`, `{"bundle": "a", "principals": ["x"], "scope": {"repo": ""}}`,
		`{"bundle": "a", "principals": ["x"], "scope": {"repo": "[a"}}`, `{"id": "hive:x", "bundle": "a", "principals": ["x"]}`,
		`{"bundle": "a", "principals": ["x"], "extra": 1}`, `{"id": "i", "bundle": "a", "principals": ["x"]}, {"id": "i", "bundle": "b", "principals": ["x"]}`,
	} {
		if _, err := Parse([]byte(`{"bundle_assignments": [` + bad + `]}`)); err == nil || !strings.Contains(err.Error(), "bundle_assignments") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestCheckBundles(t *testing.T) {
	assign := func(s string) *Policy {
		return mustParse(t, `{"groups": {"g": ["m"], "o": []}, "bundle_assignments": [`+s+`]}`)
	}
	fresh := bundlesAged(0)
	const gone, scoped = `{"bundle": "nope", "principals": ["x"]}`, `{"bundle": "admins", "principals": ["x"], "scope": {"repo": "a"}}`
	for _, c := range []struct {
		name     string
		b        *Bundles
		old, new string
		ok       bool
	}{
		{"known", fresh, ``, `{"bundle": "reader", "principals": ["x"], "scope": {"repo": "a"}}`, true},
		{"privileged", fresh, ``, `{"bundle": "admins", "principals": ["x"]}`, true},
		{"unknown", fresh, ``, gone, false},
		{"unknown before", fresh, gone, gone + `, {"bundle": "reader", "principals": ["x"]}`, true},
		{"privileged with a scope", fresh, ``, scoped, false},
		{"removed", nil, gone, ``, true},
		{"Hive off", nil, ``, `{"bundle": "reader", "principals": ["x"]}`, false},
		{"never fetched", NewBundles(true, domain.PolicyBundles{}, nil), ``, `{"bundle": "reader", "principals": ["x"]}`, false},
	} {
		if err := CheckBundles(c.b, assign(c.old), assign(c.new)); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrInvalidBundles) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if w := assign(gone + `,` + scoped).WithBundles(bundlesAged(time.Hour)).Warnings(); len(w) != 3 {
		t.Errorf("warnings = %q", w)
	}
	if w := assign(gone).Warnings(); len(w) != 1 {
		t.Errorf("warnings without Hive = %q", w)
	}
}

func TestDelegatedBundleChanges(t *testing.T) {
	parse := func(members, assignments string) *Policy {
		return mustParse(t, `{"groups": {"ops": [`+members+`], "devs": [], "mine": ["onboarder"]},
			"bundle_assignments": [{"bundle": "admins", "principals": ["group:ops"]}`+assignments+`]}`).WithBundles(bundlesAged(time.Hour))
	}
	old := parse(`"ann"`, ``)
	onboarder := Caller{Subject: "onboarder"}
	for _, c := range []struct {
		name string
		next *Policy
		ok   bool
	}{
		{"ordinary bundle", parse(`"ann"`, `, {"bundle": "reader", "principals": ["group:devs"]}`), true},
		{"privileged bundle", parse(`"ann"`, `, {"bundle": "admins", "principals": ["group:devs"]}`), false},
		{"unknown bundle", parse(`"ann"`, `, {"bundle": "nope", "principals": ["group:devs"]}`), false},
		{"member of a group with a privileged bundle", parse(`"ann", "bob"`, ``), false},
		{"everyone", parse(`"ann"`, `, {"bundle": "reader", "principals": ["*"]}`), false},
		{"oneself", parse(`"ann"`, `, {"bundle": "reader", "principals": ["onboarder"]}`), false},
		{"own group", parse(`"ann"`, `, {"bundle": "reader", "principals": ["group:mine"]}`), false},
	} {
		if err := CheckDelegated(t.Context(), nil, old, c.next, onboarder); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	for who, want := range map[string]bool{"ann": true, "boss": true, "eve": true, "bob": false, "wendy": false} {
		if got := old.NamesPrivileged(Caller{Subject: who}); got != want {
			t.Errorf("%s holds a privileged bundle = %t, want %t", who, got, want)
		}
	}

	super := parse(`"ann"`, `, {"bundle": "reader", "principals": ["group:super_admin"]}`)
	if err := CheckSuperAdmins(t.Context(), nil, old, super, onboarder); !errors.Is(err, ErrSuperAdminRequired) {
		t.Errorf("assignment to super admins: %v", err)
	}
}
