package policy

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

const evalDoc = `{
	"groups": {
		"super_admin": ["sue", "newcomer"], "leads": ["lee", "lead-*"], "empty": [], "writers": ["wes", "lee"],
	},
	"combine": [
		{"repo": "*", "principals": ["group:leads"], "capabilities": ["*"]},
		{"repo": "flow*", "principals": ["ann", "team:eng"], "capabilities": ["repo:write", "repo:read"], "branches": ["feat/*", "fix/*"]},
		{"repo": "flow", "principals": ["ann"], "capabilities": ["*"]},
		{"repo": "*", "principals": ["pylon"], "capabilities": ["bundle:act-for-user", "bundle:read"]},
		{"repo": "bundle:prj_1/*", "principals": ["nexus"], "capabilities": ["bundle:upload", "repo:read"]},
		{"repo": "prj_1/*", "principals": ["mistaken"], "capabilities": ["bundle:upload"]},
		{"repo": "*", "principals": ["*"], "capabilities": ["pr:read"]},
		{"repo": "*", "principals": ["ci-*", "group:writers"], "capabilities": ["issue:write"], "branches": ["x"]},
		{"repo": "flow", "principals": ["bea"], "capabilities": ["repo:forge_admin", "key:manage"]},
		{"repo": "*", "principals": ["*", "a*b", "team:gone"], "capabilities": ["bundle:upload-for-owner"]},
		{"id": "gil-rule", "principals": ["gil"], "grants": [
			{"permission": "combine:*:read", "scope": {"repo": "flow*"}},
			{"permission": "combine:repo:write", "scope": {"repo": "flow", "branch": "feat/*"}},
			{"permission": "combine:repo:write", "scope": {"repo": "proto"}},
			{"permission": "combine:bundle:upload", "scope": {"bundle": "prj_1/*"}},
			{"permission": "combine:bundle:act-for-user"},
		]},
		{"principals": ["gia"], "grants": [{"permission": "*"}]},
		// Patterns that match web apps, repositories or both in unusual ways.
		{"repo": "b*", "principals": ["odd-b"], "capabilities": ["*", "bundle:read", "key:manage"]},
		{"repo": "?undle:prj_[1-2]/{a,b}", "principals": ["odd-class"], "capabilities": ["*", "bundle:read"]},
		{"repo": "{flow,bundle:prj_2/*}", "principals": ["odd-either"], "capabilities": ["repo:write", "bundle:promote"], "branches": ["x"]},
		{"repo": "[!f]*/a", "principals": ["odd-not"], "capabilities": ["repo:read", "bundle:upload"]},
		{"repo": "**", "principals": ["odd-all"], "capabilities": ["*", "bundle:read"]},
		{"repo": "bundles*", "principals": ["odd-repo"], "capabilities": ["repo:read", "bundle:read"]},
		{"repo": "bundle:prj_1", "principals": ["odd-no-app"], "capabilities": ["repo:read", "bundle:read"]},
		{"repo": "*:prj_1/a", "principals": ["odd-colon"], "capabilities": ["repo:read", "bundle:read"]},
		{"principals": ["odd-grants"], "grants": [
			{"permission": "combine:repo:read", "scope": {"repo": "[b]undle:*"}},
			{"permission": "combine:bundle:read", "scope": {"bundle": "{prj_2,x}/?"}},
			{"permission": "combine:bundle:upload", "scope": {"bundle": "prj_1"}},
		]},
	],
	"bundle_assignments": [
		{"id": "w", "bundle": "writer", "principals": ["group:writers"], "scope": {"repo": "flow*"}},
		{"bundle": "protos", "principals": ["pat"], "scope": {"repo": "*-api"}},
		{"bundle": "protos", "principals": ["paul"], "scope": {"repo": "*"}},
		{"bundle": "features", "principals": ["fay"]},
	]}`

func evalTeams(checked time.Time) *Teams {
	return NewTeams(true, domain.TeamDirectory{CheckedAt: checked, Teams: []domain.Team{
		{Slug: "eng", Members: []domain.TeamMember{{Principal: domain.Principal{Kind: "agent", ID: "bot"}}}},
	}}, domain.TeamSyncSettings{StaleAfter: time.Hour})
}

func evalPeople() *People {
	var list []Candidate
	for _, name := range []string{"sue", "lee", "ann", "bot", "boss", "wes", "ci-1", "lead-x", "stranger", "root", "nexus"} {
		human := name == "sue" || name == "lee"
		c := Caller{Subject: name, Username: name, NameVouched: true, Human: human, Principal: domain.Principal{Kind: "agent", ID: name}}
		list = append(list, Candidate{Name: name, Caller: c})
	}
	// Someone who picked a name.
	list = append(list, Candidate{Name: "ci-fake", Caller: Caller{Subject: "sub-fake", Username: "ci-fake", Human: true}})
	return NewPeople(list, map[string]Caller{"sub-fake": {Subject: "sub-fake", Username: "ci-fake", Human: true}})
}

// TestEvalAgreesWithEnforcement compares eval with Allows, for everyone, every
// capability and many resources.
func TestEvalAgreesWithEnforcement(t *testing.T) {
	t.Parallel()
	people := evalPeople()
	base := mustParse(t, evalDoc).WithBootstrap(Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"boot-super"}})
	names := slices.Sorted(maps.Keys(base.Names()))
	for _, c := range people.list {
		names = append(names, c.Name)
	}
	repos := []string{"flow", "flow-api", "proto-api", "proto", "prj_1/a", "other", "bundles"}
	branches := []string{"feat/a", "fix/b", "master", "x"}
	apps := []string{"prj_1/a", "prj_2/a"}

	for label, p := range map[string]*Policy{
		"fresh":      base.WithTeams(evalTeams(time.Now())).WithBundles(bundlesAged(0)),
		"stale":      base.WithTeams(evalTeams(time.Now().Add(-2 * time.Hour))).WithBundles(bundlesAged(time.Hour)),
		"no bundles": base,
	} {
		// Slow with the race detector and coverage.
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			somewhere := map[string]bool{}
			allowed := 0
			for _, repo := range repos {
				for _, branch := range branches {
					for _, app := range apps {
						e := NewEvaluator(p, people, map[string]string{"repo": repo, "branch": branch, "bundle": app}, false)
						for _, name := range names {
							for _, d := range e.Everything(name) {
								capability, _ := SharedPermission(d.GetPermission())
								// What the checks pass: see sharedScopes.
								keys := sharedCapabilityOf(capability).scopeKeys
								r, b := "", ""
								if slices.Contains(keys, scopeRepo) {
									r = repo
								}
								if slices.Contains(keys, scopeBranch) {
									b = branch
								}
								if slices.Contains(keys, scopeBundle) {
									r = "bundle:" + app
								}
								want := p.Allows(people.Lookup(name), capability, r, b)
								if d.GetAllowed() != want || want == (d.GetDeniedReason() != "") || want != (len(d.GetSources()) > 0) {
									t.Errorf("%s: %s %s on %q %q = %v, want %t", label, name, capability, r, b, d, want)
								}
								if want {
									allowed++
									somewhere[name+" "+capability] = true
								}
								for _, s := range d.GetSources() {
									if explicitOnly(capability) && (s.GetKind() != "rule" || s.GetGrant().GetPermission() != sharedName(capability)) {
										t.Errorf("%s: %s %s has the source %v", label, name, capability, s)
									}
								}
							}
						}
					}
				}
			}
			if allowed == 0 {
				t.Fatal("nothing is allowed")
			}
			any := NewEvaluator(p, people, nil, true)
			for _, name := range names {
				for _, d := range any.Everything(name) {
					capability, _ := SharedPermission(d.GetPermission())
					want := somewhere[name+" "+capability]
					if name == "pat" && capability == "repo:read" {
						want = false // two different patterns: the limit in the contract
					}
					if d.GetAllowed() != want {
						t.Errorf("%s: anywhere %s %s = %v, want %t", label, name, capability, d, want)
					}
				}
			}

			// The list has exactly those who are allowed by more than "*".
			e := NewEvaluator(p, people, map[string]string{"repo": "flow", "branch": "feat/a", "bundle": "prj_1/a"}, false)
			for _, c := range sharedCapabilities {
				var got []string
				for _, d := range e.WhoMay(c.capability, "") {
					got = append(got, d.GetPrincipal())
					if strings.HasPrefix(d.GetPrincipal(), "team:") {
						continue
					}
					if again := e.May(d.GetPrincipal(), c.capability); fmt.Sprint(again) != fmt.Sprint(d) {
						t.Errorf("%s: %s: listed %v, asked %v", label, c.capability, d, again)
					}
				}
				if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
					t.Errorf("%s: who may %s = %q", label, c.capability, got)
				}
				for _, name := range names {
					own := slices.ContainsFunc(e.May(name, c.capability).GetSources(), func(s *policyv1.GrantSource) bool {
						return name == "*" || s.GetMatchedPrincipal() != "*"
					})
					if own != slices.Contains(got, name) {
						t.Errorf("%s: who may %s = %q; %s is allowed: %t", label, c.capability, got, name, own)
					}
				}
			}
		})
	}
}

// describe returns the principals with their sources in short.
func describe(ds []*policyv1.EvalDecision) string {
	var out []string
	for _, d := range ds {
		s := d.GetPrincipal() + d.GetDeniedReason()
		for _, src := range d.GetSources() {
			scope := func(m map[string]string) string {
				var kv []string
				for _, k := range slices.Sorted(maps.Keys(m)) {
					kv = append(kv, k+"="+m[k])
				}
				return "{" + strings.Join(kv, ",") + "}"
			}
			s += fmt.Sprintf(" %s/%s%s%s:%s:%s%s", src.GetKind(), src.GetRule(), src.GetBundle(), src.GetBundleAssignment(),
				src.GetMatchedPrincipal(), src.GetGrant().GetPermission(), scope(src.GetGrant().GetScope()))
			if len(src.GetAssignmentScope()) > 0 {
				s += scope(src.GetAssignmentScope())
			}
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func TestEvalSources(t *testing.T) {
	p := mustParse(t, evalDoc).WithBootstrap(Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"sue"}})
	fresh := p.WithTeams(evalTeams(time.Now())).WithBundles(bundlesAged(0))
	stale := p.WithTeams(evalTeams(time.Now().Add(-2 * time.Hour))).WithBundles(bundlesAged(time.Hour))
	builtin := "root bootstrap/:root:*{}\nsue super_admin/:group:super_admin:*{} super_admin/:sue:*{}"

	for _, c := range []struct {
		name       string
		pol        *Policy
		resource   map[string]string
		anywhere   bool
		who, capab string
		query      string
		want       string
	}{
		{
			name: "every source", pol: fresh, resource: map[string]string{"repo": "flow", "branch": "feat/a"}, who: "ann", capab: "repo:write",
			want: "ann rule/rules[1]:ann:combine:repo:write{branch=feat/*,repo=flow*} rule/rules[2]:ann:combine:repo:write{repo=flow}",
		},
		{
			name: "no branch given", pol: fresh, resource: map[string]string{"repo": "flow"}, who: "ann", capab: "repo:write",
			want: "ann rule/rules[2]:ann:combine:repo:write{repo=flow}",
		},
		{name: "no repository given", pol: fresh, who: "ann", capab: "repo:write", want: "annno_grant"},
		{
			name: "both patterns count anywhere", pol: fresh, anywhere: true, who: "bot", capab: "repo:write",
			want: "bot rule/rules[1]:team:eng:combine:repo:write{branch=feat/*,repo=flow*} rule/rules[1]:team:eng:combine:repo:write{branch=fix/*,repo=flow*}",
		},
		{
			name: "bundle with both scopes", pol: fresh, resource: map[string]string{"repo": "proto-api"}, who: "pat", capab: "repo:read",
			want: "pat bundle/protosbundle_assignments[1]:pat:combine:repo:read{repo=proto*}{repo=*-api}",
		},
		{
			name: "rule with grants", pol: fresh, resource: map[string]string{"repo": "flow", "branch": "feat/a"}, who: "gil", capab: "repo:write",
			want: "gil rule/gil-rule:gil:combine:repo:write{branch=feat/*,repo=flow}",
		},
		{name: "rule with grants, no branch given", pol: fresh, resource: map[string]string{"repo": "flow"}, who: "gil", capab: "repo:write", want: "gilno_grant"},
		{
			name: "rule with grants, wildcard", pol: fresh, resource: map[string]string{"repo": "flow-api"}, who: "gil", capab: "issue:read",
			want: "gil rule/gil-rule:gil:combine:*:read{repo=flow*}",
		},
		{
			name: "rule with grants, anywhere", pol: fresh, anywhere: true, who: "gil", capab: "repo:write",
			want: "gil rule/gil-rule:gil:combine:repo:write{branch=feat/*,repo=flow} rule/gil-rule:gil:combine:repo:write{repo=proto}",
		},
		{name: "rule with grants, everything", pol: fresh, who: "gia", capab: "policy:read", want: "gia rule/rules[11]:gia:*{}"},
		{name: "different patterns anywhere", pol: fresh, anywhere: true, who: "pat", capab: "repo:read", want: "patno_grant"},
		{
			name: "pattern and star anywhere", pol: fresh, anywhere: true, who: "paul", capab: "repo:read",
			want: "paul bundle/protosbundle_assignments[2]:paul:combine:repo:read{repo=proto*}{repo=*}",
		},
		{
			name: "unusual pattern for a web app", pol: fresh, resource: map[string]string{"bundle": "prj_1/a"}, who: "odd-b", capab: "bundle:read",
			want: "odd-b rule/rules[12]:odd-b:combine:bundle:read{bundle=*}",
		},
		{
			name: "unusual pattern anywhere", pol: fresh, anywhere: true, who: "odd-b", capab: "bundle:read",
			want: "odd-b rule/rules[12]:odd-b:combine:bundle:read{bundle=*}",
		},
		{name: "central assignment", pol: fresh, who: "boss", capab: "policy:admin", want: "boss bundle/adminshive:role-admins:boss:*:policy:admin{}"},
		{name: "stale bundles", pol: stale, who: "boss", capab: "policy:admin", want: "bossbundles_stale"},
		{name: "unknown team", pol: stale, resource: map[string]string{"repo": "flow", "branch": "fix/a"}, who: "bot", capab: "repo:write", want: "botteam_membership_unknown"},
		{name: "explicit only", pol: fresh, who: "sue", capab: "bundle:act-for-user", want: "sueno_grant"},
		{name: "who may, explicit only", pol: fresh, capab: "bundle:act-for-user", want: "gil rule/gil-rule:gil:combine:bundle:act-for-user{}\npylon rule/rules[3]:pylon:combine:bundle:act-for-user{}"},
		{
			name: "who may, wildcards and people not seen yet", pol: fresh, capab: "policy:admin",
			want: "boss bundle/adminshive:role-admins:boss:*:policy:admin{}\ngia rule/rules[11]:gia:*{}\nlead-* rule/rules[0]:group:leads:*{}\nlead-x rule/rules[0]:group:leads:*{}\n" +
				"lee rule/rules[0]:group:leads:*{}\nnewcomer super_admin/:group:super_admin:*{}\n" + builtin,
		},
		{
			name: "who may, scoped privileged", pol: fresh, capab: "repo:forge_admin", resource: map[string]string{"repo": "flow"}, query: "BE",
			want: "bea rule/rules[8]:bea:combine:repo:forge_admin{repo=flow}",
		},
		{name: "a repository does not narrow keys", pol: fresh, anywhere: true, capab: "key:manage", query: "bea", want: ""},
		{
			name: "who may, team", pol: stale, capab: "repo:write", resource: map[string]string{"repo": "flow", "branch": "fix/a"}, query: "eng",
			want: "team:eng rule/rules[1]:team:eng:combine:repo:write{branch=fix/*,repo=flow*}",
		},
		{
			name: "who may, everyone", pol: fresh, capab: "pr:read", query: "*", resource: map[string]string{"repo": "x"},
			want: "* rule/rules[6]:*:combine:pr:read{}\n" + "lead-* rule/rules[0]:group:leads:*{} rule/rules[6]:*:combine:pr:read{}",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := NewEvaluator(c.pol, evalPeople(), c.resource, c.anywhere)
			var ds []*policyv1.EvalDecision
			if c.who != "" {
				ds = append(ds, e.May(c.who, c.capab))
			} else {
				ds = e.WhoMay(c.capab, c.query)
			}
			if got := describe(ds); got != c.want {
				t.Errorf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
}

// scopes compiles one scope for each of patterns, all for key.
func scopes(t *testing.T, key string, patterns ...string) []scopeMatcher {
	t.Helper()
	var out []scopeMatcher
	for _, p := range patterns {
		m, err := compileScope(map[string]string{key: p})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestSatisfiable(t *testing.T) {
	for _, c := range []struct {
		patterns []string
		want     bool
	}{
		{[]string{"flow*", "flow*"}, true},
		{[]string{"*", "flow*"}, true},
		{[]string{"flow", "flow"}, true},
		{[]string{"flow", "hive"}, false},
		// A literal and a pattern of every kind.
		{[]string{"flow-api", "flow*"}, true},
		{[]string{"flow-api", "**"}, true},
		{[]string{"flow-api", "flow?api"}, true},
		{[]string{"flow-api", "flow[-_]api"}, true},
		{[]string{"flow", "{flow,hive}"}, true},
		{[]string{"flow", `fl\ow`}, true},
		{[]string{"team/flow", "team*"}, true}, // policies have no separators
		{[]string{"flow-api", "hive*"}, false},
		{[]string{"flow", "flow?"}, false},
		{[]string{"Flow", "flow*"}, false},
		// Nothing with special syntax is a literal, even if it matches one value.
		{[]string{"{flow,hive}", "*w"}, false},
		{[]string{"{flow}", "flow*"}, false},
		{[]string{"[f]low", "flow*"}, false},
		{[]string{"flow?", "flow*"}, false},
		{[]string{`fl\ow`, "flow*"}, false},
		{[]string{`flow\*`, "flow*"}, false},
		{[]string{`flow\`, "flow*"}, false},
		// Characters that are special only in other places.
		{[]string{"a,b}]", "a*"}, true},
		{[]string{"flow*", "*-api"}, false},
		{[]string{"**", "flow*"}, false},
		// self stands for the caller's own resource.
		{[]string{"self", "s*"}, false},
		{[]string{"self", "{self,x}"}, false},
		{[]string{"self", "flow"}, false},
		{[]string{"self", "*"}, true},
		{[]string{"self", "self"}, true},
		// Three scopes.
		{[]string{"flow*", "*-api", "flow-api"}, true},
		{[]string{"flow*", "*-api", "flow"}, false},
		{[]string{"flow*", "*", "flow-api"}, true},
		{[]string{"flow*", "flow-api", "flow-web"}, false},
		{[]string{"flow*", "flow*", "*-api"}, false},
		{[]string{"flow-api", "flow-api", "*-api"}, true},
		{[]string{"self", "s*", "self"}, false},
	} {
		for _, key := range []string{scopeRepo, scopeBranch} {
			list := scopes(t, key, c.patterns...)
			for i := range list {
				for j := range list {
					if i == j {
						continue
					}
					order := []scopeMatcher{list[i], list[j]}
					for k := range list {
						if k != i && k != j {
							order = append(order, list[k])
						}
					}
					if got := satisfiable(order...); got != c.want {
						t.Errorf("%s %q, scopes %d and %d first: %t, want %t", key, c.patterns, i, j, got, c.want)
					}
				}
			}
		}
	}

	// What a repository pattern can reach still counts, unlike for branches.
	for key, want := range map[string]bool{scopeRepo: false, scopeBranch: true} {
		list := scopes(t, key, "bundle:p/a", "bundle:*")
		if satisfiable(list...) != want || satisfiable(list[1], list[0]) != want {
			t.Errorf("%s with a colon: want %t", key, want)
		}
	}
	// Each key is on its own.
	repo, branch := scopes(t, scopeRepo, "flow", "flow*"), scopes(t, scopeBranch, "feat/a", "fix/*")
	if !satisfiable(repo[0], branch[1], repo[1]) || satisfiable(repo[0], branch[0], repo[1], branch[1]) {
		t.Error("keys are mixed up")
	}
}

// TestEvalAnywhereIsSomewhere gives bundles and assignments every pair of some
// patterns. Named resources are decided by what both patterns match, in eval as in
// enforcement, and "anywhere" never allows what no named resource allows.
func TestEvalAnywhereIsSomewhere(t *testing.T) {
	patterns := []string{
		"*", "**", "flow*", "*-api", "flow-api", "flow", "hive", "{flow,hive}", "flow?api", "[f]low", `fl\ow`, `flow\*`,
		"self", "s*", "bundle:p/a", "bundle:*", "a:b", "b*",
	}
	names := []string{"flow-api", "flow", "hive", "flow*", "self", "some", "b", "x-api"}
	for _, key := range []string{scopeRepo, scopeBranch} {
		newly := 0
		for _, own := range patterns {
			for _, assigned := range patterns {
				data, err := json.Marshal(map[string]any{
					"version": "1", "max_age": "3600s",
					"bundles": []any{map[string]any{"name": "b", "grants": []any{
						map[string]any{"permission": "combine:repo:write", "scope": map[string]string{key: own}},
					}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				doc, err := json.Marshal(map[string]any{"combine": []any{}, "bundle_assignments": []any{
					map[string]any{"bundle": "b", "principals": []string{"pat"}, "scope": map[string]string{key: assigned}},
				}})
				if err != nil {
					t.Fatal(err)
				}
				p := mustParse(t, string(doc)).WithBundles(NewBundles(true, domain.PolicyBundles{Data: string(data), CheckedAt: time.Now()}, nil))
				people := NewPeople(nil, nil)

				both := scopes(t, key, own, assigned)
				somewhere := false
				for _, name := range append([]string{"bundle:p/a", "a:b"}, names...) {
					resource := map[string]string{"repo": "r", "branch": "main"}
					if key == scopeRepo && strings.Contains(name, ":") {
						continue // not a repository name
					}
					resource[key] = name
					// Pat is in no team, so no repository is pat's own.
					matches := func(p *pattern) bool {
						return (key != scopeRepo || p.text != scopeSelf) && p.Match(name)
					}
					want := matches(both[0][key]) && matches(both[1][key])
					got := NewEvaluator(p, people, resource, false).May("pat", "repo:write").GetAllowed()
					enforced := p.Allows(people.Lookup("pat"), "repo:write", resource["repo"], resource["branch"])
					if got != want || enforced != want {
						t.Errorf("%s %q and %q on %q: eval %t, enforced %t, want %t", key, own, assigned, name, got, enforced, want)
					}
					somewhere = somewhere || got
				}
				anywhere := NewEvaluator(p, people, nil, true).May("pat", "repo:write").GetAllowed()
				if anywhere && !somewhere {
					t.Errorf("%s %q and %q: allowed anywhere, but on no named resource", key, own, assigned)
				}
				if anywhere && own != assigned && own != "*" && assigned != "*" {
					newly++
				}
			}
		}
		if newly == 0 {
			t.Errorf("%s: no pair counts because of a literal", key)
		}
	}
}
