package policy

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// repoPatterns are repo patterns and whether they name repositories.
var repoPatterns = map[string]bool{
	"flow": true, "flow*": true, "work/*": true, "7*": true, "f{low,oo}": true,
	"*": false, "**": false, "?*": false, "[a-z]*": false, "{flow,*}": false, "{flow,work/*}": false, "/*": false, `\**`: false,
}

func ruleJSON(t *testing.T, r Rule) string {
	t.Helper()
	doc, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

// checkReleaseRight checks that a delegated admin may add and remove what entry,
// under the key of a document, gives, or neither.
func checkReleaseRight(t *testing.T, b *Bundles, key, entry, capability string, ok bool) {
	t.Helper()
	without := mustParse(t, `{}`).WithBundles(b)
	with := mustParse(t, `{"`+key+`": [`+entry+`]}`).WithBundles(b)
	for change, docs := range map[string][2]*Policy{"add": {without, with}, "remove": {with, without}} {
		err := CheckDelegated(t.Context(), nil, docs[0], docs[1], Caller{Subject: "me"})
		if (err == nil) != ok || err != nil && (!errors.Is(err, ErrProtected) || !strings.Contains(err.Error(), capability) || !strings.Contains(err.Error(), "grant") && !strings.Contains(err.Error(), "unless")) {
			t.Errorf("%s %s: %v, want allowed = %t", change, entry, err, ok)
		}
	}
	if err := CheckDelegated(t.Context(), nil, with, with.Clone(), Caller{Subject: "me"}); err != nil {
		t.Errorf("keeping %s: %v", entry, err)
	}
}

func TestCheckDelegated_ReleaseRights(t *testing.T) {
	// check tries both forms of a rule. An empty repo is a grant without one.
	check := func(capability, repo string, branches []string, ok bool) {
		t.Helper()
		if repo != "" {
			checkReleaseRight(t, nil, "combine", ruleJSON(t, Rule{Repo: repo, Principals: []string{"x"}, Capabilities: []string{"issue:read", capability}, Branches: branches}), capability, ok)
		}
		if capability != capRepoWrite && capability != capPRMerge && len(branches) > 0 {
			return
		}
		grants := []Grant{{Permission: "combine:issue:read"}}
		for i := range max(1, len(branches)) {
			scope := map[string]string{}
			if repo != "" {
				scope[scopeRepo] = repo
			}
			if len(branches) > 0 {
				scope[scopeBranch] = branches[i]
			}
			grants = append(grants, Grant{Permission: sharedName(capability), Scope: scope})
		}
		checkReleaseRight(t, nil, "combine", ruleJSON(t, Rule{Principals: []string{"x"}, Grants: grants}), capability, ok)
	}

	for repo, named := range repoPatterns {
		check(capPRMerge, repo, nil, false)
		check(capPRMerge, repo, []string{"feat/*"}, false)
		check(capRepoAdmin, repo, nil, false)
		check(capWebhookAdmin, repo, nil, named)
		check(capRepoWrite, repo, nil, false)
		check(capRepoWrite, repo, []string{"feat/*"}, named)
		check("repo:read", repo, nil, true)
		check("pr:write", repo, nil, true)
	}
	for _, capability := range []string{capPRMerge, capRepoAdmin, capWebhookAdmin, capRepoWrite} {
		check(capability, "", nil, false)
	}
	check(capRepoWrite, "", []string{"feat/*"}, false)
	check("repo:read", "", nil, true)

	for _, c := range []struct {
		branches string
		ok       bool
	}{
		{"feat/*", true},
		{"fix/login", true},
		{"feat/* fix/* build/x-?", true},
		{"feat/{a,b}", true},
		{"agent/* wip/x", true},
		{"agent*", false},
		{"wip", false},
		{"*", false},
		{"**", false},
		{"master", false},
		{"{feat/*,master}", false},
		{"{feat/*,fix/*}", false},
		{"feat*", false},
		{"feat", false},
		{"feature/*", false},
		{"Feat/*", false},
		{"release/*", false},
		{"f*/x", false},
		{"feat/* master", false},
		{"* feat/*", false},
		{"feat/* fix*", false},
	} {
		check(capRepoWrite, "flow", strings.Fields(c.branches), c.ok)
	}

	// Permissions with a wildcard give these rights too.
	for permission, capability := range map[string]string{"combine:*:merge": capPRMerge, "*:*:admin": capRepoAdmin, "combine:*:write": capRepoWrite} {
		checkReleaseRight(t, nil, "combine", `{"principals": ["x"], "grants": [{"permission": "`+permission+`", "scope": {"repo": "flow"}}]}`, capability, false)
	}
	checkReleaseRight(t, nil, "combine", `{"principals": ["x"], "grants": [{"permission": "combine:repo:write", "scope": {"repo": "flow", "branch": "fix/*"}}]}`, capRepoWrite, true)

	// Holding them does not protect anyone.
	old := mustParse(t, `{"groups": {"g": ["a"], "h": []}, "combine": [{"repo": "*", "principals": ["group:g", "x"], "capabilities": ["repo:admin", "pr:merge"]}]}`)
	next := old.Clone()
	next.Groups["h"] = []string{"a", "x"}
	if err := CheckDelegated(t.Context(), nil, old, next, Caller{Subject: "me"}); err != nil {
		t.Error(err)
	}
	if old.NamesPrivileged(Caller{Subject: "x"}) || old.NamesPrivileged(Caller{Subject: "a"}) {
		t.Error("repo:admin makes its holder protected")
	}
}

// Adding a member to a group counts as giving what the group has, removing one
// does not.
func TestCheckDelegated_ReleaseRightsByGroup(t *testing.T) {
	plain := releaseBundles()
	central := releaseBundles()
	// Hive's assignments cannot name a group today, see addCentral.
	central.central = []BundleAssignment{{ID: "c", Bundle: "merge", Principals: []string{"group:g"}}}
	rule := func(principal, repo, capability string, branches ...string) string {
		return `"combine": [` + ruleJSON(t, Rule{Repo: repo, Principals: []string{"y", principal}, Capabilities: []string{"issue:read", capability}, Branches: branches}) + `]`
	}
	assignment := func(bundle, scope string) string {
		return `"bundle_assignments": [{"bundle": "` + bundle + `", "principals": ["group:g"], "scope": ` + scope + `}]`
	}
	for _, c := range []struct {
		name, rest string
		b          *Bundles
		// capability is the reason to refuse new members, or empty.
		capability string
	}{
		{"merge", rule("group:g", "flow", capPRMerge), plain, capPRMerge},
		{"repo admin", rule("group:g", "flow", capRepoAdmin), plain, capRepoAdmin},
		{"write without branches", rule("group:g", "flow", capRepoWrite), plain, capRepoWrite},
		{"write to every repository", rule("group:g", "*", capRepoWrite, "feat/*"), plain, capRepoWrite},
		{"write to work branches", rule("group:g", "flow", capRepoWrite, "feat/*", "agent/*", "wip/*"), plain, ""},
		{"webhooks of every repository", rule("group:g", "*", capWebhookAdmin), plain, capWebhookAdmin},
		{"webhooks", rule("group:g", "flow", capWebhookAdmin), plain, ""},
		{"read", rule("group:g", "*", "repo:read"), plain, ""},
		{"another group", rule("group:gg", "flow", capPRMerge), plain, ""},
		{"a principal of that name", rule("g", "flow", capPRMerge), plain, ""},
		{"spaces around the principal", rule(" group:g ", "flow", capPRMerge), plain, capPRMerge},
		{"grant", `"combine": [{"principals": ["group:g"], "grants": [{"permission": "combine:pr:merge", "scope": {"repo": "flow"}}]}]`, plain, capPRMerge},
		{"bundle", assignment("merge", `{}`), plain, capPRMerge},
		{"bundle without limits", assignment("write", `{"repo": "flow"}`), plain, capRepoWrite},
		{"bundle with limits", assignment("write", `{"repo": "flow", "branch": "wip/*"}`), plain, ""},
		{"central assignment", `"tests": []`, central, capPRMerge},
	} {
		doc := func(groups string) *Policy {
			return mustParse(t, `{"groups": {"other": ["a"]`+groups+`}, `+c.rest+`}`).WithBundles(c.b)
		}
		none, empty, one, two, swapped := doc(``), doc(`, "g": []`), doc(`, "g": ["a"]`), doc(`, "g": ["a", "b"]`), doc(`, "g": ["b"]`)
		for _, s := range []struct {
			change    string
			old, next *Policy
			adds      bool
		}{
			{"add", one, two, true},
			{"add to an empty group", empty, one, true},
			{"swap", one, swapped, true},
			{"create, also again", none, one, true},
			{"create empty", none, empty, false},
			{"remove", two, one, false},
			{"remove the last", one, empty, false},
			{"delete", two, none, false},
			{"keep", two, two.Clone(), false},
		} {
			err := CheckDelegated(t.Context(), nil, s.old, s.next, Caller{Subject: "me"})
			if !s.adds || c.capability == "" {
				if err != nil {
					t.Errorf("%s: %s: %v", c.name, s.change, err)
				}
				continue
			}
			if !errors.Is(err, ErrProtected) || !strings.Contains(err.Error(), `group "g"`) || !strings.Contains(err.Error(), "has "+c.capability) || !strings.Contains(err.Error(), "you may") {
				t.Errorf("%s: %s: %v", c.name, s.change, err)
			}
		}
	}

	// A name with spaces is another group, but the rule for it counts.
	old := mustParse(t, `{"groups": {"g ": []}, `+rule("group:g ", "flow", capPRMerge)+`}`)
	next := old.Clone()
	next.Groups["g "] = []string{"a"}
	if err := CheckDelegated(t.Context(), nil, old, next, Caller{Subject: "me"}); !errors.Is(err, ErrProtected) {
		t.Errorf("group name with a space: %v", err)
	}

	// A group and its rule in one save.
	for capability, ok := range map[string]bool{capPRMerge: false, capRepoAdmin: false, capRepoWrite: false, capWebhookAdmin: true} {
		next := mustParse(t, `{"groups": {"g": ["a"]}, `+rule("group:g", "flow", capability)+`}`)
		if err := CheckDelegated(t.Context(), nil, mustParse(t, `{}`), next, Caller{Subject: "me"}); (err == nil) != ok || err != nil && !errors.Is(err, ErrProtected) {
			t.Errorf("group with a rule for %s: %v", capability, err)
		}
	}
}

func releaseBundles() *Bundles {
	return NewBundles(true, domain.PolicyBundles{CheckedAt: time.Now(), Data: `{"version": "v1", "max_age": "3600s", "bundles": [
		{"name": "write", "grants": [{"permission": "combine:repo:read"}, {"permission": "combine:repo:write"}]},
		{"name": "write-feat", "grants": [{"permission": "combine:repo:write", "scope": {"branch": "feat/*"}}]},
		{"name": "write-flow", "grants": [{"permission": "combine:repo:write", "scope": {"repo": "flow", "branch": "feat/*"}}]},
		{"name": "write-all", "grants": [{"permission": "combine:repo:write", "scope": {"repo": "*", "branch": "*"}}]},
		{"name": "merge", "grants": [{"permission": "combine:pr:merge", "scope": {"repo": "flow"}}]},
		{"name": "admin", "grants": [{"permission": "combine:repo:admin"}]},
		{"name": "hooks", "grants": [{"permission": "combine:webhook:admin"}]},
		{"name": "read", "grants": [{"permission": "*:*:read"}]}
	]}`}, nil)
}

func TestCheckDelegated_ReleaseRightsByBundle(t *testing.T) {
	b := releaseBundles()
	if len(b.Problems()) > 0 || b.State() != BundlesActive {
		t.Fatalf("bundles are %s: %q", b.State(), b.Problems())
	}
	for _, c := range []struct {
		bundle, scope, capability string
		ok                        bool
	}{
		{"write", `{}`, capRepoWrite, false},
		{"write", `{"repo": "flow"}`, capRepoWrite, false},
		{"write", `{"branch": "feat/*"}`, capRepoWrite, false},
		{"write", `{"repo": "flow", "branch": "feat/*"}`, capRepoWrite, true},
		{"write", `{"repo": "?*", "branch": "feat/*"}`, capRepoWrite, false},
		{"write", `{"repo": "flow", "branch": "{feat/*,master}"}`, capRepoWrite, false},
		{"write-feat", `{}`, capRepoWrite, false},
		{"write-feat", `{"repo": "work/*"}`, capRepoWrite, true},
		{"write-feat", `{"repo": "work/*", "branch": "*"}`, capRepoWrite, true},
		{"write-flow", `{}`, capRepoWrite, true},
		{"write-flow", `{"repo": "*"}`, capRepoWrite, true},
		{"write-all", `{}`, capRepoWrite, false},
		{"write-all", `{"repo": "flow", "branch": "fix/*"}`, capRepoWrite, true},
		{"merge", `{}`, capPRMerge, false},
		{"merge", `{"repo": "flow", "branch": "feat/*"}`, capPRMerge, false},
		{"admin", `{}`, capRepoAdmin, false},
		{"admin", `{"repo": "flow"}`, capRepoAdmin, false},
		{"hooks", `{}`, capWebhookAdmin, false},
		{"hooks", `{"repo": "**"}`, capWebhookAdmin, false},
		{"hooks", `{"repo": "flow"}`, capWebhookAdmin, true},
		{"read", `{}`, "", true},
	} {
		checkReleaseRight(t, b, "bundle_assignments", `{"bundle": "`+c.bundle+`", "principals": ["x"], "scope": `+c.scope+`}`, c.capability, c.ok)
	}
}

func TestCheckDelegatedBranches(t *testing.T) {
	b := releaseBundles()
	empty := mustParse(t, `{}`).WithBundles(b)
	flow := RepoBranches{Repo: "flow", Default: "master", Protected: []string{"master", "release/*"}}
	with := func(def string, protected ...string) RepoBranches {
		return RepoBranches{Repo: "flow", Default: def, Protected: protected}
	}
	rule := func(repo string, branches ...string) string {
		return `{"combine": [` + ruleJSON(t, Rule{Repo: repo, Principals: []string{"x"}, Capabilities: []string{capRepoWrite}, Branches: branches}) + `]}`
	}
	assignment := func(bundle, scope string) string {
		return `{"bundle_assignments": [{"bundle": "` + bundle + `", "principals": ["x"], "scope": ` + scope + `}]}`
	}
	for _, c := range []struct {
		name, doc string
		repo      RepoBranches
		ok        bool
	}{
		{"ordinary", rule("flow", "feat/*", "fix/x"), flow, true},
		{"default branch by wildcard", rule("fl*", "feat/*"), with("feat/main"), false},
		{"default branch by name", rule("flow", "fix/*", "feat/main"), with("feat/main"), false},
		{"another branch than the default", rule("flow", "feat/x"), with("feat/main"), true},
		{"unknown default branch", rule("flow", "feat/*"), with(""), false},
		{"protected name", rule("flow", "feat/*"), with("master", "feat/stable"), false},
		{"protected name, not matched", rule("flow", "feat/x*"), with("master", "feat/stable"), true},
		{"protected pattern", rule("flow", "feat/x"), with("master", "feat/*"), false},
		{"protected pattern, not matched", rule("flow", "feat/x"), with("master", "feat/y*"), true},
		{"narrower protected pattern", rule("flow", "feat/*"), with("master", "feat/v*"), false},
		{"wider protected pattern", rule("flow", "feat/v*"), with("master", "feat/*"), false},
		{"patterns that start alike", rule("flow", "feat/*-a"), with("master", "feat/*-b"), false},
		{"patterns that start differently", rule("flow", "feat/a*"), with("master", "feat/b*"), true},
		{"protected pattern without a start", rule("flow", "feat/*"), with("master", "*-stable"), false},
		{"everything protected", rule("flow", "feat/x"), with("master", "*"), false},
		{"invalid protected pattern", rule("flow", "feat/x"), with("master", "[a"), false},
		{"another repository", rule("scope", "feat/*"), with("feat/main"), true},
		{"grant", `{"combine": [{"principals": ["x"], "grants": [{"permission": "combine:repo:write", "scope": {"repo": "flow", "branch": "feat/*"}}]}]}`, with("feat/main"), false},
		{"another capability", `{"combine": [{"principals": ["x"], "repo": "flow", "capabilities": ["repo:read"]}]}`, with("feat/main"), true},
		{"bundle", assignment("write-flow", `{}`), with("feat/main"), false},
		{"bundle with a narrower scope", assignment("write-flow", `{"branch": "feat/x*"}`), with("feat/main"), true},
		{"bundle for another repository", assignment("write-feat", `{"repo": "scope"}`), with("feat/main"), true},
	} {
		list := func(matches func(string) bool) ([]RepoBranches, error) {
			return slices.DeleteFunc([]RepoBranches{c.repo}, func(r RepoBranches) bool { return !matches(r.Repo) }), nil
		}
		next := mustParse(t, c.doc).WithBundles(b)
		for change, docs := range map[string][2]*Policy{"add": {empty, next}, "remove": {next, empty}} {
			if err := CheckDelegatedBranches(docs[0], docs[1], list); (err == nil) != c.ok || err != nil && !errors.Is(err, ErrProtected) {
				t.Errorf("%s: %s: %v", c.name, change, err)
			}
		}
		if err := CheckDelegatedBranches(next, next.Clone(), list); err != nil {
			t.Errorf("%s: unchanged: %v", c.name, err)
		}
	}

	// The same for new members of a group, but not for those who leave.
	for _, rest := range []string{
		`"combine": [` + ruleJSON(t, Rule{Repo: "flow", Principals: []string{"group:g"}, Capabilities: []string{capRepoWrite}, Branches: []string{"wip/*"}}) + `]`,
		`"bundle_assignments": [{"bundle": "write", "principals": ["group:g"], "scope": {"repo": "flow", "branch": "wip/*"}}]`,
	} {
		one := mustParse(t, `{"groups": {"g": ["a"]}, `+rest+`}`).WithBundles(b)
		two := mustParse(t, `{"groups": {"g": ["a", "b"]}, `+rest+`}`).WithBundles(b)
		for _, c := range []struct {
			repo RepoBranches
			ok   bool
		}{{flow, true}, {with("wip/main"), false}, {with("master", "wip/stable-*"), false}, {with(""), false}} {
			list := func(func(string) bool) ([]RepoBranches, error) { return []RepoBranches{c.repo}, nil }
			if err := CheckDelegatedBranches(one, two, list); (err == nil) != c.ok || err != nil && (!errors.Is(err, ErrProtected) || !strings.Contains(err.Error(), `group "g"`) || !strings.Contains(err.Error(), capRepoWrite)) {
				t.Errorf("add a member, %+v: %v", c.repo, err)
			}
			if err := CheckDelegatedBranches(two, one, list); err != nil {
				t.Errorf("remove a member, %+v: %v", c.repo, err)
			}
		}
	}

	broken := errors.New("broken")
	fail := func(func(string) bool) ([]RepoBranches, error) { return nil, broken }
	if err := CheckDelegatedBranches(empty, mustParse(t, rule("flow", "feat/*")), fail); !errors.Is(err, broken) || errors.Is(err, ErrProtected) {
		t.Errorf("failed list: %v", err)
	}
}
