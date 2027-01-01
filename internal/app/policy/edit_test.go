package policy

import (
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/domain"
)

const commentedDoc = `// file header
{
	// about flow
	"flow": [{"project": "*"}], // flow line
	// above groups
	"groups": { // groups line
		// the people
		"admin": [
			"kaz", // the boss
			"ana",
		], // admin line
		// gone soon
		"old": ["x"],
	},
	"combine": [
		// everything
		{"id": "all", "repo": "*", "principals": ["group:admin"], "capabilities": ["*"]}, // all line
		// no id
		{"repo": "flow", "principals": ["ops"], "capabilities": ["*"]},
		/* writers */
		{
			"id": "w", // inside
			"repo": "app*",
			"principals": ["bot"], // who
			// what
			"capabilities": ["repo:write"],
			"branches": ["feat/*"],
		},
	],
	"mystery": {"a": 1 /* one */},
	// the end
}
`

func sharedDraft(t *testing.T, p *Policy, doc *policyv1.Policy) *Draft {
	t.Helper()
	d, err := p.NewSharedDraft(doc)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSharedDraft_KeepsKeysAndComments(t *testing.T) {
	p := mustParse(t, commentedDoc)

	// Unchanged. Dropped: header, above groups, groups line, no id, the end.
	d := sharedDraft(t, p, p.Shared())
	src := string(d.Source)
	if !d.Valid() || d.CommentsDropped != 5 {
		t.Errorf("valid = %t, dropped %d, want 5: %v\n%s", d.Valid(), d.CommentsDropped, d.Issues, src)
	}
	for _, want := range []string{
		"about flow", "flow line", "the people", "the boss", "admin line", "gone soon", "everything", "all line", "writers", "inside", "who", "what", "one",
		`"mystery"`, `"flow"`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("lost %q:\n%s", want, src)
		}
	}
	for _, gone := range []string{"file header", "above groups", "groups line", "no id", "the end"} {
		if strings.Contains(src, gone) {
			t.Errorf("kept %q", gone)
		}
	}
	if !proto.Equal(d.Policy.Shared(), p.Shared()) {
		t.Errorf("changed: %v", d.Policy.Shared())
	}
	// The scoped "*" is still written as before.
	if r := d.Policy.Combine[1]; r.Repo != "flow" || len(r.Capabilities) != 1 || r.Capabilities[0] != "*" {
		t.Errorf("scoped * = %+v", r)
	}

	// Edit what has comments: they all stay, wherever they were.
	doc := p.Shared()
	doc.Groups = doc.Groups[:1] // drops "old" with its comment
	doc.Groups[0].Members = []string{"ana", "new"}
	doc.Rules[2].Principals = []string{"robot"}
	doc.Rules[2].Grants = []*policyv1.Grant{{Permission: "combine:repo:read"}, {Permission: "combine:issue:read", Scope: map[string]string{"repo": "x"}}}
	d = sharedDraft(t, p, doc)
	src = string(d.Source)
	if !d.Valid() || d.CommentsDropped != 6 {
		t.Errorf("valid = %t, dropped %d, want 6: %v\n%s", d.Valid(), d.CommentsDropped, d.Issues, src)
	}
	for _, want := range []string{"the people", "the boss", "admin line", "writers", "inside", "who", "what", `"mystery"`} {
		if !strings.Contains(src, want) {
			t.Errorf("lost %q:\n%s", want, src)
		}
	}
	if !proto.Equal(d.Policy.Shared(), doc) {
		t.Errorf("saved %v\nwant %v", d.Policy.Shared(), doc)
	}
	// Editing the result again changes nothing more.
	if again := sharedDraft(t, d.Policy, d.Policy.Shared()); string(again.Source) != src || again.CommentsDropped != 0 {
		t.Errorf("not stable, dropped %d:\n%s", again.CommentsDropped, again.Source)
	}
}

func TestSharedDraft_Forms(t *testing.T) {
	p := mustParse(t, `{}`)
	grant := func(permission string, scope ...string) *policyv1.Grant {
		g := &policyv1.Grant{Permission: permission}
		for i := 0; i < len(scope); i += 2 {
			if g.Scope == nil {
				g.Scope = map[string]string{}
			}
			g.Scope[scope[i]] = scope[i+1]
		}
		return g
	}
	for _, c := range []struct {
		name   string
		grants []*policyv1.Grant
		want   string // part of the document without spaces
	}{
		{"bare star", []*policyv1.Grant{grant("*")}, `"capabilities":["*"]`},
		{"star for every repository", []*policyv1.Grant{grant("*", "repo", "*")}, `"capabilities":["*"]`},
		{"plain", []*policyv1.Grant{grant("combine:repo:read", "repo", "a"), grant("combine:issue:read", "repo", "a")}, `"repo":"a","principals":["u"],"capabilities":["repo:read","issue:read"]`},
		{"alias", []*policyv1.Grant{grant("repo:read")}, `"capabilities":["repo:read"]`},
		{"branches", []*policyv1.Grant{grant("combine:repo:write", "branch", "a"), grant("combine:repo:write", "branch", "b")}, `"branches":["a","b"]`},
		{"two repositories", []*policyv1.Grant{grant("combine:repo:read", "repo", "a"), grant("combine:repo:read", "repo", "b")}, `"grants":[`},
		{"wildcard", []*policyv1.Grant{grant("combine:*:read")}, `"grants":[{"permission":"combine:*:read"}]`},
		{"web app", []*policyv1.Grant{grant("combine:bundle:upload", "bundle", "p/*")}, `"repo":"bundle:p/*"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := sharedDraft(t, p, &policyv1.Policy{Rules: []*policyv1.Rule{{Principals: []string{"u"}, Grants: c.grants}}})
			if !d.Valid() {
				t.Fatalf("issues: %v", d.Issues)
			}
			doc, err := d.Policy.Canonical()
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(doc), c.want) {
				t.Errorf("document %s lacks %s", doc, c.want)
			}
		})
	}
}

func TestSharedDraft_Issues(t *testing.T) {
	rule := func(permission string, scope map[string]string) *policyv1.Policy {
		return &policyv1.Policy{Rules: []*policyv1.Rule{{Principals: []string{"u"}, Grants: []*policyv1.Grant{{Permission: permission, Scope: scope}}}}}
	}
	for _, c := range []struct {
		name, code, path string
		warning          bool
		doc              *policyv1.Policy
	}{
		{"unknown", "unknown_permission", "rules[0].grants[0].permission", false, rule("combine:repo:fly", nil)},
		{"other service", "unknown_permission", "rules[0].grants[0].permission", false, rule("flow:item:write", nil)},
		{"wildcard action", "unknown_permission", "rules[0].grants[0].permission", false, rule("combine:policy:*", nil)},
		{"explicit-only by wildcard", "unknown_permission", "rules[0].grants[0].permission", false, rule("*:bundle:act-for-user", nil)},
		{"scoped star", "privileged_scoped", "rules[0].grants[0].scope", false, rule("*", map[string]string{"repo": "a"})},
		{"scoped policy admin", "privileged_scoped", "rules[0].grants[0].scope", false, rule("combine:policy:admin", map[string]string{"repo": "a"})},
		{"scoped policy admin by wildcard", "privileged_scoped", "rules[0].grants[0].scope", false, rule("*:policy:admin", map[string]string{"repo": "*"})},
		{"key of another permission", "unknown_scope_key", "rules[0].grants[0].scope", false, rule("combine:repo:forge_admin", map[string]string{"branch": "a"})},
		{"undeclared key", "unknown_scope_key", "rules[0].grants[0].scope", false, rule("combine:repo:read", map[string]string{"project": "a"})},
		{"useless key", "unknown_scope_key", "rules[0].grants[0].scope", true, rule("combine:repo:read", map[string]string{"branch": "a"})},
		{"pattern", "invalid_pattern", "rules[0].grants[0].scope", false, rule("combine:repo:read", map[string]string{"repo": "[a"})},
		{"alias", "alias", "rules[0].grants[0].permission", true, rule("repo:read", nil)},
		{"no principals", "empty_principals", "rules[0].principals", false, &policyv1.Policy{Rules: []*policyv1.Rule{{Grants: []*policyv1.Grant{{Permission: "*"}}}}}},
		{"no grants", "empty_grants", "rules[0].grants", false, &policyv1.Policy{Rules: []*policyv1.Rule{{Principals: []string{"u"}}}}},
		{"group twice", "duplicate_group", "groups[1].name", false, &policyv1.Policy{Groups: []*policyv1.Group{{Name: "a"}, {Name: "a"}}}},
		{"member", "empty_principals", "groups[0].members[0]", false, &policyv1.Policy{Groups: []*policyv1.Group{{Name: "z", Members: []string{""}}, {Name: "a"}}}},
		{"test principal", "invalid_principal", "tests[0].principal", false, &policyv1.Policy{Tests: []*policyv1.AssertionTest{{Principal: "group:a", Allow: []string{"combine:repo:read"}}}}},
		{"test permission", "unknown_permission", "tests[0].deny[0]", false, &policyv1.Policy{Tests: []*policyv1.AssertionTest{{Principal: "a", Deny: []string{"*"}}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := sharedDraft(t, mustParse(t, `{}`), c.doc)
			if d.Valid() != c.warning || len(d.Issues) != 1 {
				t.Fatalf("valid = %t, issues %v", d.Valid(), d.Issues)
			}
			if i := d.Issues[0]; i.GetCode() != c.code || i.GetPath() != c.path || (i.GetSeverity() == "warning") != c.warning || i.GetMessage() == "" {
				t.Errorf("issue = %v", i)
			}
		})
	}

	d := NewDraft([]byte("{\n  \"groups\": x}"))
	if d.Valid() || len(d.Issues) != 1 || d.Issues[0].GetLine() != 2 || d.Issues[0].GetColumn() == 0 {
		t.Errorf("syntax error: %v", d.Issues)
	}
}

func TestGrantRules(t *testing.T) {
	p := mustParse(t, `{"combine": [
		{"id": "r", "principals": ["u"], "grants": [
			{"permission": "combine:*:read", "scope": {"repo": "a*"}},
			{"permission": "repo:write", "scope": {"repo": "a", "branch": "feat/*"}},
			{"permission": "combine:repo:forge_admin", "scope": {"repo": "a"}},
			{"permission": "combine:bundle:upload", "scope": {"bundle": "p/*"}},
			{"permission": "combine:key:manage", "scope": {"repo": "a"}},
		]},
		{"principals": ["star"], "grants": [{"permission": "*", "scope": {"repo": "*"}}]},
		{"principals": ["boss"], "grants": [{"permission": "*:policy:admin"}]},
	]}`)
	for _, c := range []struct {
		who, capability, repo, branch string
		want                          bool
	}{
		{"u", "issue:read", "ab", "", true},
		{"u", "issue:read", "b", "", false},
		{"u", CapPolicyRead, "", "", false},
		{"u", CapBundleRead, BundleTarget("p", "x"), "", false},
		{"u", "repo:write", "a", "feat/x", true},
		{"u", "repo:write", "a", "main", false},
		{"u", CapRepoForgeAdmin, "a", "", true},
		{"u", CapRepoForgeAdmin, "b", "", false},
		{"u", CapBundleUpload, BundleTarget("p", "x"), "", true},
		{"u", CapBundleUpload, "p/x", "", false},
		{"u", "key:manage", "", "", false},
		{"u", "key:manage", "a", "", false},
		{"star", CapPolicyAdmin, "", "", true},
		{"star", CapRepoForgeAdmin, "x", "", true},
		{"star", CapActForUser, "", "", false},
		{"boss", CapPolicyAdmin, "", "", true},
		{"boss", "repo:read", "a", "", true},
		{"boss", CapActForUser, "", "", false},
	} {
		if got := p.Allows(Caller{Username: c.who}, c.capability, c.repo, c.branch); got != c.want {
			t.Errorf("%s %s on %q %q = %t", c.who, c.capability, c.repo, c.branch, got)
		}
	}

	for who, want := range map[string]bool{"u": true, "star": true, "boss": true, "nobody": false} {
		if got := p.NamesPrivileged(Caller{Username: who}); got != want {
			t.Errorf("NamesPrivileged(%s) = %t", who, got)
		}
	}
	if ok, err := p.HasAdminGrant(t.Context(), nil); err != nil || !ok {
		t.Errorf("HasAdminGrant = %t, %v", ok, err)
	}

	for _, doc := range []string{
		`{"combine": [{"principals": ["u"], "repo": "a", "grants": [{"permission": "*"}]}]}`,
		`{"combine": [{"id": "a", "principals": ["u"], "grants": [{"permission": "*"}]}, {"id": "a", "principals": ["u"], "grants": [{"permission": "*"}]}]}`,
		`{"combine": [{"principals": ["u"], "grants": []}]}`,
		`{"combine": [{"principals": ["u"], "grants": [{"permission": "*", "deny": true}]}]}`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("accepted %s", doc)
		}
	}
}

func TestCheckDelegated_GrantRules(t *testing.T) {
	old := mustParse(t, `{
		"groups": {"power": ["kaz"]},
		"combine": [
			{"principals": ["group:power"], "grants": [{"permission": "combine:repo:forge_admin", "scope": {"repo": "a"}}]},
			{"principals": ["dev"], "grants": [{"permission": "combine:repo:read"}]},
		],
	}`)
	caller := Caller{Username: "ops"}
	edit := func(change func(p *Policy)) error {
		next := old.Clone()
		change(next)
		doc, err := next.Canonical()
		if err != nil {
			t.Fatal(err)
		}
		return CheckDelegated(t.Context(), nil, old, mustParse(t, string(doc)), caller)
	}
	grant := func(permission string) func(p *Policy) {
		return func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Principals: []string{"x"}, Grants: []Grant{{Permission: permission}}})
		}
	}
	for name, change := range map[string]func(p *Policy){
		"star":                 grant("*"),
		"policy by wildcard":   grant("*:policy:admin"),
		"forge admin":          grant("combine:repo:forge_admin"),
		"remove a protected":   func(p *Policy) { p.Combine = p.Combine[1:] },
		"rename a protected":   func(p *Policy) { p.Combine[0].ID = "x" },
		"join protected group": func(p *Policy) { p.Groups["power"] = append(p.Groups["power"], "x") },
		"widen by a group": func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Principals: []string{"group:power"}, Grants: []Grant{{Permission: "combine:repo:read"}}})
		},
	} {
		if err := edit(change); err == nil {
			t.Errorf("%s: allowed", name)
		}
	}
	for name, change := range map[string]func(p *Policy){
		"ordinary":          grant("combine:pr:write"),
		"ordinary wildcard": grant("combine:*:read"),
		"remove ordinary":   func(p *Policy) { p.Combine = p.Combine[:1] },
	} {
		if err := edit(change); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAssertions(t *testing.T) {
	p := mustParse(t, `{
		"groups": {"devs": ["dev"], "super_admin": ["sub-1"]},
		"combine": [
			{"id": "w", "repo": "app", "principals": ["group:devs"], "capabilities": ["repo:write", "repo:read"], "branches": ["feat/*"]},
			{"repo": "*", "principals": ["ci-*"], "capabilities": ["*"]},
		],
		"tests": [
			{"name": "dev", "principal": "dev", "resource": {"repo": "app", "branch": "feat/x"}, "allow": ["combine:repo:write", "repo:read"], "deny": ["combine:repo:admin"]},
			{"principal": "dev", "resource": {"repo": "app"}, "allow": ["combine:repo:read"], "deny": ["combine:repo:write"]},
			{"principal": "sub-1", "allow": ["combine:policy:admin"], "deny": ["combine:bundle:act-for-user"]},
			{"principal": "ci-1", "allow": ["combine:policy:admin"], "deny": ["combine:bundle:act-for-user"]},
		],
	}`)
	if err := p.CheckAssertions(); err != nil {
		t.Error(err)
	}
	results := p.RunAssertions()
	if len(results) != 9 {
		t.Fatalf("results = %v", results)
	}
	if r := results[0]; r.GetPermission() != "combine:repo:write" || r.GetTestName() != "dev" || len(r.GetSources()) != 1 ||
		r.GetSources()[0].GetRule() != "w" || r.GetSources()[0].GetMatchedPrincipal() != "group:devs" || r.GetSources()[0].GetGrant().GetScope()["branch"] != "feat/*" {
		t.Errorf("result = %v", r)
	}
	if s := results[5].GetSources(); len(s) != 1 || s[0].GetKind() != "super_admin" {
		t.Errorf("super admin sources = %v", s)
	}

	p.Tests[0].Deny = []string{"combine:repo:read"}
	if err := p.CheckAssertions(); err == nil || !strings.Contains(err.Error(), `"dev" must not have combine:repo:read branch=feat/x repo=app`) {
		t.Errorf("err = %v", err)
	}

	// Invalid tests never disable a policy in force, but are never saved.
	bad := mustParse(t, `{"tests": [{"name": "x", "subject": "u", "expect": "allow"}]}`)
	if err := bad.CheckAssertions(); err == nil {
		t.Error("invalid tests pass")
	}
}

// TestAssertionSourcesMatchChecks compares the tests with the real checks.
func TestAssertionSourcesMatchChecks(t *testing.T) {
	p := mustParse(t, `{"combine": [
		{"repo": "app*", "principals": ["a"], "capabilities": ["*"], "branches": ["m*"]},
		{"repo": "*", "principals": ["b"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["c"], "capabilities": ["*"], "branches": ["m*"]},
		{"principals": ["d"], "grants": [{"permission": "*:*:read"}, {"permission": "repo:write", "scope": {"branch": "m*"}}]},
		{"repo": "bundle:p/*", "principals": ["e"], "capabilities": ["bundle:read", "bundle:upload"]},
		// These match web apps too, though they do not start with "bundle:".
		{"repo": "b*", "principals": ["g"], "capabilities": ["*", "bundle:read"]},
		{"repo": "{app1,bundle:p/*}", "principals": ["h"], "capabilities": ["repo:write", "bundle:promote"], "branches": ["m*"]},
		{"repo": "*u*", "principals": ["i"], "capabilities": ["bundle:read"]},
		{"repo": "{app1,bundle:q/*}", "principals": ["j"], "capabilities": ["repo:read", "bundle:read"]},
	]}`)
	for _, who := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		for c := range KnownCapabilities {
			keys := sharedCapabilityOf(c).scopeKeys
			for _, repo := range []string{"app1", "other"} {
				for _, branch := range []string{"main", "x"} {
					resource := map[string]string{"repo": repo, "branch": branch, "bundle": "p/x"}
					target, on := "", ""
					for _, key := range keys {
						switch key {
						case scopeRepo:
							target = repo
						case scopeBundle:
							target = BundleTarget("p", "x")
						case scopeBranch:
							on = branch
						}
					}
					caller := Caller{Subject: who, Username: who, NameVouched: true}
					if got, want := len(p.sources(caller, c, resource)) > 0, p.Allows(caller, c, target, on); got != want {
						t.Errorf("%s %s on %v = %t, checks say %t", who, c, resource, got, want)
					}
				}
			}
		}
	}
}

// TestAssertions_WebAppsByRepoPattern has repo patterns that match both
// repositories and web apps.
func TestAssertions_WebAppsByRepoPattern(t *testing.T) {
	p := mustParse(t, `{
		"combine": [
			{"repo": "b*", "principals": ["b"], "capabilities": ["repo:read", "bundle:read"]},
			{"repo": "{flow,bundle:prj_2/*}", "principals": ["either"], "capabilities": ["repo:read", "bundle:read"]},
		],
		"tests": [
			{"principal": "b", "resource": {"bundle": "prj_1/a"}, "allow": ["combine:bundle:read"], "deny": ["combine:repo:read"]},
			{"principal": "b", "resource": {"repo": "b1"}, "allow": ["combine:repo:read"], "deny": ["combine:bundle:read"]},
			{"principal": "either", "resource": {"repo": "flow", "bundle": "prj_2/a"}, "allow": ["combine:repo:read", "combine:bundle:read"]},
			{"principal": "either", "resource": {"repo": "flow", "bundle": "prj_1/a"}, "deny": ["combine:bundle:read"]},
		],
	}`)
	if err := p.CheckAssertions(); err != nil {
		t.Error(err)
	}
}

func TestAssertions_Teams(t *testing.T) {
	p := mustParse(t, `{
		"combine": [{"repo": "*", "principals": ["team:flow"], "capabilities": ["repo:read"]}],
		"tests": [
			{"principal": "flow-lead", "allow": ["combine:repo:read"]},
			{"principal": "ana", "allow": ["combine:repo:read"]},
			{"principal": "sam", "deny": ["combine:repo:read"]},
			{"principal": "eve", "deny": ["combine:repo:read"]},
		],
	}`)
	teams := func(age time.Duration) *Teams {
		member := func(kind, id, username string) domain.TeamMember {
			return domain.TeamMember{Principal: domain.Principal{Kind: kind, ID: id}, Username: username}
		}
		return NewTeams(true, domain.TeamDirectory{CheckedAt: time.Now().Add(-age), Teams: []domain.Team{{Slug: "flow", Members: []domain.TeamMember{
			member(domain.PrincipalAgent, "flow-lead", ""),
			member(domain.PrincipalUser, "sub-ana", "ana"),
			// Two people with one username: the test can mean neither.
			member(domain.PrincipalUser, "sub-1", "sam"), member(domain.PrincipalUser, "sub-2", "sam"),
		}}}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
	}
	if err := p.WithTeams(teams(0)).CheckAssertions(); err != nil {
		t.Error(err)
	}
	// Like in real checks, a team grants nothing while its members are not known.
	for name, tm := range map[string]*Teams{"none": nil, "stale": teams(2 * time.Hour)} {
		if err := p.WithTeams(tm).CheckAssertions(); err == nil || !strings.Contains(err.Error(), "flow-lead") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
