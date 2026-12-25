package policy

import "testing"

func TestAllowsRef(t *testing.T) {
	p := mustParse(t, `{
		"groups": {"super_admin": ["boss"]},
		"combine": [
			{"repo": "app", "principals": ["limited", "both"], "capabilities": ["repo:write"], "branches": ["feat/*"]},
			{"repo": "app", "principals": ["both"], "capabilities": ["repo:write"]},
			{"repo": "app", "principals": ["free"], "capabilities": ["repo:write"]},
			{"repo": "app", "principals": ["star"], "capabilities": ["repo:write"], "branches": ["feat/*", "*"]},
			{"repo": "app", "principals": ["superstar"], "capabilities": ["repo:write"], "branches": ["**"]},
			{"repo": "app", "principals": ["all"], "capabilities": ["*"]},
			{"repo": "app", "principals": ["all-limited"], "capabilities": ["*"], "branches": ["feat/*"]},
			{"repo": "app", "principals": ["reader"], "capabilities": ["repo:read"]},
			{"principals": ["grant"], "grants": [{"permission": "combine:repo:write", "scope": {"repo": "app"}}]},
			{"principals": ["grant-limited"], "grants": [{"permission": "combine:repo:write", "scope": {"repo": "app", "branch": "feat/*"}}]},
			{"principals": ["grant-star"], "grants": [{"permission": "combine:repo:write", "scope": {"repo": "app", "branch": "*"}}]}
		],
		"bundle_assignments": [
			{"bundle": "writer", "principals": ["bundle"]},
			{"bundle": "writer", "principals": ["assignment-limited"], "scope": {"branch": "feat/*"}},
			{"bundle": "writer", "principals": ["assignment-star"], "scope": {"branch": "*"}},
			{"bundle": "features", "principals": ["bundle-limited"]},
			{"bundle": "features", "principals": ["bundle-limited-star"], "scope": {"branch": "*"}}
		]}`).WithBundles(bundlesAged(0)).WithBootstrap(Bootstrap{Admins: []string{"root"}})

	for who, want := range map[string]struct{ feature, master, outside bool }{
		"limited":             {true, false, false},
		"both":                {true, true, true},
		"free":                {true, true, true},
		"star":                {true, true, true},
		"superstar":           {true, true, false},
		"all":                 {true, true, true},
		"all-limited":         {true, false, false},
		"reader":              {},
		"grant":               {true, true, true},
		"grant-limited":       {true, false, false},
		"grant-star":          {true, true, true},
		"bundle":              {true, true, true},
		"assignment-limited":  {true, false, false},
		"assignment-star":     {true, true, true},
		"bundle-limited":      {true, false, false},
		"bundle-limited-star": {true, false, false},
		"root":                {true, true, true},
		"boss":                {true, true, true},
		"nobody":              {},
	} {
		c := Caller{Subject: who, Username: who, NameVouched: true, Human: who == "boss"}
		for ref, allowed := range map[string]bool{
			"refs/heads/feat/x": want.feature, "refs/heads/master": want.master,
			"refs/tags/v1": want.outside, "refs/tags/feat/x": want.outside, "refs/notes/feat/x": want.outside,
			"feat/x": want.outside, "refs/heads/": want.outside, "": want.outside,
		} {
			if got := p.AllowsRef(c, "app", ref); got != allowed {
				t.Errorf("%s on %q = %t, want %t", who, ref, got, allowed)
			}
		}
		if got := p.AllowsOutsideBranches(c, "app"); got != want.outside {
			t.Errorf("%s outside branches = %t, want %t", who, got, want.outside)
		}
		// The first check of a push asks about any branch.
		if got := p.Allows(c, "repo:write", "app", ""); got != want.feature {
			t.Errorf("%s without a branch = %t, want %t", who, got, want.feature)
		}
		c.Scopes = []string{"repo:read"}
		if p.AllowsOutsideBranches(c, "app") {
			t.Errorf("%s: a key without repo:write may write tags", who)
		}
	}
	if !p.AllowsOutsideBranches(Caller{Subject: "free", Scopes: []string{"repo:write"}}, "app") {
		t.Error("a key with repo:write may not write tags")
	}
	if p.AllowsOutsideBranches(Caller{Subject: "limited", Scopes: []string{"repo:write"}}, "app") {
		t.Error("the scope of a key lifts the limit to branches")
	}
	if p.AllowsOutsideBranches(Caller{Subject: "free"}, "other") {
		t.Error("the repository does not count")
	}
}
