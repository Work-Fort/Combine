package policy

import (
	"strings"
	"testing"
)

func TestTeamRightsWarnings(t *testing.T) {
	const limits = " (not limited to named repositories and work branches)"
	rule := func(repo, capability, rest string) string {
		return `{"combine": [{"repo": "x", "principals": ["bob"], "capabilities": ["repo:read"]},
			{"repo": "` + repo + `", "principals": ["team:eng"], "capabilities": ["` + capability + `"]` + rest + `}]}`
	}
	grants := func(list string) string {
		return `{"combine": [{"principals": ["team:eng"], "grants": [` + list + `]}]}`
	}
	assign := func(bundle, scope string) string {
		return `{"bundle_assignments": [{"bundle": "` + bundle + `", "principals": ["team:eng"], "scope": ` + scope + `}]}`
	}
	type check struct {
		doc, path, rights string
	}
	checks := map[string]check{
		"read":                   {rule("*", "repo:read", ""), "", ""},
		"limited write":          {rule("flow", "repo:write", `, "branches": ["feat/*"]`), "", ""},
		"write everywhere":       {rule("*", "repo:write", `, "branches": ["feat/*"]`), "rules[1]", "repo:write" + limits},
		"write on all branches":  {rule("flow", "repo:write", ""), "rules[1]", "repo:write" + limits},
		"write on master":        {rule("flow", "repo:write", `, "branches": ["feat/*", "master"]`), "rules[1]", "repo:write" + limits},
		"webhooks of one":        {rule("flow", "webhook:admin", ""), "", ""},
		"webhooks of all":        {rule("*", "webhook:admin", ""), "rules[1]", "webhook:admin (not limited to named repositories)"},
		"several rights":         {rule("flow", `pr:merge", "repo:read", "repo:admin`, ""), "rules[1]", "pr:merge, repo:admin"},
		"grants":                 {grants(`{"permission": "combine:repo:read"}, {"permission": "combine:pr:merge", "scope": {"repo": "flow"}}, {"permission": "combine:repo:write"}, {"permission": "combine:repo:write"}`), "rules[0]", "pr:merge, repo:write" + limits},
		"star grant":             {grants(`{"permission": "*"}`), "rules[0]", "*"},
		"web app grant":          {grants(`{"permission": "combine:bundle:read", "scope": {"bundle": "prj_1/*"}}`), "rules[0]", "bundle:read"},
		"limited grant":          {grants(`{"permission": "combine:repo:write", "scope": {"repo": "flow", "branch": "feat/*"}}`), "", ""},
		"grant of nothing":       {grants(`{"permission": "combine:repo:admin", "scope": {"branch": "feat/*"}}`), "", ""},
		"bundle":                 {assign("write", `{}`), "bundle_assignments[0]", "repo:write" + limits},
		"limited bundle":         {assign("write", `{"repo": "flow", "branch": "feat/*"}`), "", ""},
		"bundle with its limits": {assign("write-flow", `{}`), "", ""},
		"merge bundle":           {assign("merge", `{"branch": "feat/*"}`), "bundle_assignments[0]", "pr:merge"},
		"bundle of nothing":      {assign("admin", `{"branch": "feat/*"}`), "", ""},
		"read bundle":            {assign("read", `{}`), "", ""},
		"unknown bundle":         {assign("gone", `{}`), "", ""},
	}
	for _, c := range []string{
		"*", CapPolicyRead, CapPolicyOnboard, CapPolicyAdmin, CapAgentKeyManage, CapRepoForgeAdmin, CapActForUser,
		CapBundleUploadForOwner, CapBundleUpload, CapBundleRead, CapBundlePromote, capPRMerge, capRepoAdmin,
	} {
		checks[c] = check{rule("*", c, ""), "rules[1]", c}
	}
	for name, c := range checks {
		p := mustParse(t, c.doc).WithBundles(releaseBundles())
		got := p.TeamRightsWarnings()
		if c.rights == "" {
			if len(got) > 0 {
				t.Errorf("%s: warnings = %q, want none", name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Path != c.path || !strings.Contains(got[0].Message, `team "eng" strong rights: `+c.rights+";") ||
			!strings.HasPrefix(got[0].Message, strings.Replace(c.path, "rules", "combine", 1)) || !strings.Contains(got[0].Message, "group") {
			t.Errorf("%s: warnings = %q, want one for %s with %q", name, got, c.path, c.rights)
		}
		if all := p.Warnings(); len(got) == 1 && (len(all) == 0 || all[len(all)-1] != got[0].Message) {
			t.Errorf("%s: Warnings() = %q", name, all)
		}
		group := mustParse(t, strings.ReplaceAll(c.doc, "team:eng", "group:eng")).WithBundles(releaseBundles())
		if got := group.TeamRightsWarnings(); len(got) > 0 {
			t.Errorf("%s for a group: warnings = %q", name, got)
		}
	}
}

func TestTeamRightsWarnings_Principals(t *testing.T) {
	p := mustParse(t, `{"combine": [{"repo": "flow", "principals": ["team:eng", "group:eng", "bob", " team:eng", "team:ops", "team:x*"], "capabilities": ["pr:merge"]}]}`)
	got := p.TeamRightsWarnings()
	if len(got) != 2 || !strings.Contains(got[0].Message, `team "eng"`) || !strings.Contains(got[1].Message, `team "ops"`) {
		t.Errorf("warnings = %q, want one for each team", got)
	}
	// Hive's own assignments are not in the document.
	central := strings.Replace(testBundles, `"bundle": "reader", "principals": ["team:eng"]`, `"bundle": "writer", "principals": ["team:eng"]`, 1)
	cache := releaseBundles().cache
	cache.Data = central
	b := NewBundles(true, cache, nil)
	if len(b.central) == 0 || b.central[0].Bundle != "writer" {
		t.Fatalf("central assignments = %v", b.central)
	}
	if got := mustParse(t, `{}`).WithBundles(b).TeamRightsWarnings(); len(got) > 0 {
		t.Errorf("warnings about central assignments = %q", got)
	}
	if got := (*Policy)(nil).Warnings(); got != nil {
		t.Errorf("warnings of no policy = %q", got)
	}
}
