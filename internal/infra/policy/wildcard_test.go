package policy_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
)

// vouched is an agent whose issuer assigned it a username.
func vouched(sub, username string) auth.Identity {
	return auth.Identity{Subject: sub, Username: username, AuthMethod: "oidc", Type: "agent", NameTrust: auth.NameVouched}
}

func TestWildcardGrants(t *testing.T) {
	p := mustParse(t, `{
		"groups": {"workers": ["ci-*", "named"], "super_admin": ["kaz*"], "lone": ["*"], "literal-*": ["named"]},
		"combine": [
			{"repo": "direct", "principals": ["local-worker-*"], "capabilities": ["repo:write"]},
			{"repo": "grouped", "principals": ["group:workers"], "capabilities": ["repo:write"]},
			{"repo": "super", "principals": ["group:super_admin"], "capabilities": ["repo:write"]},
			{"repo": "lone", "principals": ["group:lone"], "capabilities": ["repo:write"]},
			{"repo": "broken", "principals": ["a*b", "**", "x**", " sp-*", "team:eng-*", "team:*", "group:work*", "group:literal-*"], "capabilities": ["repo:write"]},
			{"repo": "t", "principals": ["t*"], "capabilities": ["repo:write"]},
			{"repo": "all", "principals": ["*"], "capabilities": ["repo:write"]},
		],
	}`).WithTeams(teamsAged(0, team("eng-1", agent("member"))))

	for name, c := range map[string]struct {
		id   auth.Identity
		repo string
		want bool
	}{
		"picked username":          {oidc("sub-1", "local-worker-1"), "direct", false},
		"picked, in a group":       {oidc("sub-1", "ci-7"), "grouped", false},
		"picked, named exactly":    {oidc("sub-1", "named"), "grouped", true},
		"assigned username":        {vouched("sub-1", "local-worker-1"), "direct", true},
		"assigned, in a group":     {vouched("sub-1", "ci-7"), "grouped", true},
		"subject":                  {oidc("local-worker-1", "other"), "direct", true},
		"bare prefix":              {mtls("local-worker-"), "direct", false},
		"shorter":                  {mtls("local-worker"), "direct", false},
		"other prefix":             {mtls("my-local-worker-1"), "direct", false},
		"other case":               {mtls("Local-worker-1"), "direct", false},
		"token group":              {oidc("s", "x", "local-worker-1"), "direct", false},
		"group member":             {mtls("ci-7"), "grouped", true},
		"exact group member":       {mtls("named"), "grouped", true},
		"group bare prefix":        {mtls("ci-"), "grouped", false},
		"super admin group":        {oidc("s", "kazw"), "super", false},
		"bare star as a member":    {mtls("bot"), "lone", false},
		"named as the lone star":   {mtls("*"), "lone", false},
		"everyone":                 {mtls("bot"), "all", true},
		"star in the middle":       {mtls("a*b"), "broken", false},
		"star in the middle, glob": {mtls("axb"), "broken", false},
		"two stars":                {mtls("x*1"), "broken", false},
		"leading space":            {mtls(" sp-1"), "broken", false},
		"team wildcard":            {mtls("member"), "broken", false},
		"named like the team":      {mtls("team:eng-1"), "broken", false},
		"group wildcard":           {mtls("ci-7"), "broken", false},
		"group with a star":        {mtls("named"), "broken", false},
		"claimed group":            {oidc("s", "x", "workers-2", "literal-*"), "broken", false},
		"team name by wildcard":    {mtls("team:eng-1"), "t", false},
		"name by the same one":     {mtls("tom"), "t", true},
	} {
		if got := p.Allows(policy.CallerOf(c.id), "repo:write", c.repo, "main"); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}

	// A wildcard never makes a super admin, not even one literally so named.
	p = p.WithBootstrap(policy.Bootstrap{Admins: []string{"boot*"}, SuperAdmins: []string{"boot*"}})
	for _, name := range []string{"kazw", "kaz*", "boot1", "boot*"} {
		c := policy.CallerOf(oidc(name, name))
		if p.ListedSuperAdmin(c) || p.IsSuperAdmin(c) || p.IsBootstrap(c) {
			t.Errorf("%s has super admin or bootstrap rights", name)
		}
	}

	scoped := mtls("local-worker-1")
	scoped.Scopes = []string{"repo:read"}
	if p.Allows(policy.CallerOf(scoped), "repo:write", "direct", "") {
		t.Error("token scopes ignored for a wildcard grant")
	}
}

func TestWildcardPolicyTests(t *testing.T) {
	results, err := policy.RunTests(mustParse(t, `{"combine":[{"repo":"app","principals":["w-*"],"capabilities":["repo:read"]}]}`), []byte(`{"tests":[
		{"name":"in","username":"w-1","repo":"app","capability":"repo:read","expect":"allow"},
		{"name":"out","username":"w-","repo":"app","capability":"repo:read","expect":"deny"}]}`))
	if err != nil || len(results) != 2 || !results[0].Passed || !results[1].Passed {
		t.Errorf("results = %+v, %v", results, err)
	}
}

func TestCheckWildcards(t *testing.T) {
	rule := func(pr string) string {
		return `{"combine":[{"repo":"app","principals":["` + pr + `"],"capabilities":["repo:read"]}]}`
	}
	member := func(group, m string) string { return `{"groups":{"` + group + `":["` + m + `"]}}` }
	for doc, ok := range map[string]bool{
		rule("*"): true, rule("ci-*"): true, rule("ci"): true, rule("team:eng"): true, rule("group:x"): true,
		member("g", "ci-*"): true, member("admin", "ci-*"): true,
		rule("**"): false, rule("*ci"): false, rule("c*i"): false, rule("c*i*"): false, rule("ci-* "): false, rule(" ci-*"): false, rule(" *"): false,
		rule("team:eng-*"): false, rule("team:*"): false, rule(" team:eng-*"): false, rule("group:eng-*"): false, rule(" group:eng-*"): false,
		member("g", "*"): false, member("g", "c*i"): false, member("g", "team:e*"): false, member("g", "group:e*"): false,
		member("super_admin", "kaz*"): false, member("super_admin", "*"): false, member("super_admin", "k*z"): false,
	} {
		p := mustParse(t, doc) // always loads
		err := policy.CheckWildcards(&policy.Policy{}, p)
		if (err == nil) != ok || err != nil && !errors.Is(err, policy.ErrInvalidWildcard) {
			t.Errorf("%s: %v, want ok=%v", doc, err, ok)
		}
		if w := p.WildcardWarnings(); (len(w) == 0) != ok {
			t.Errorf("%s: warnings = %q", doc, w)
		}
		// Whatever is already there never blocks an edit.
		next := p.Clone()
		next.Groups["more"] = []string{"a"}
		next.Combine = append(next.Combine, policy.Rule{Repo: "b", Principals: []string{"ok-*"}, Capabilities: []string{"repo:read"}})
		if err := policy.CheckWildcards(p, next); err != nil {
			t.Errorf("%s: unrelated edit: %v", doc, err)
		}
		if err := policy.CheckWildcards(p, &policy.Policy{}); err != nil {
			t.Errorf("%s: removal: %v", doc, err)
		}
	}
}

func TestSuperAdminWildcards(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	kaz := policy.CallerOf(oidc("sub-kaz", "kaz"))
	old := mustParse(t, `{"groups":{"super_admin":["sub-kaz","old*"]}}`)

	for doc, want := range map[string]string{
		`{"groups":{"super_admin":["sub-kaz","old*","new*"]}}`: "not a wildcard",
		`{"groups":{"super_admin":["old*"]}}`:                  "last super admin",
		`{"groups":{"super_admin":["sub-kaz"]}}`:               "",
	} {
		err := policy.CheckSuperAdmins(ctx, st, old, mustParse(t, doc), kaz)
		if want == "" && err != nil || want != "" && (!errors.Is(err, policy.ErrInvalidSuperAdmins) || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", doc, err, want)
		}
	}

	for doc, want := range map[string]bool{
		`{"groups":{"super_admin":["old*"]}}`:                                               false,
		`{"groups":{"super_admin":["kaz"]}}`:                                                true,
		`{"combine":[{"repo":"*","principals":["a*b"],"capabilities":["policy:admin"]}]}`:   false,
		`{"combine":[{"repo":"*","principals":["ops-*"],"capabilities":["policy:admin"]}]}`: true,
	} {
		if got, err := mustParse(t, doc).HasAdminGrant(ctx, st); err != nil || got != want {
			t.Errorf("HasAdminGrant(%s) = %v, %v", doc, got, err)
		}
	}
}

func TestDelegatedWildcards(t *testing.T) {
	old := mustParse(t, `{
		"groups": {"bots": ["ci-*", "x"], "broken": ["*"], "plain": ["x"], "operators": ["op-*"], "super_admin": ["zed*"], "crew": ["onb*"]},
		"combine": [
			{"repo":"*","principals":["onboarder"],"capabilities":["policy:onboard"]},
			{"repo":"*","principals":["group:operators"],"capabilities":["*"]},
			{"repo":"a","principals":["ci-*","x"],"capabilities":["repo:read"]},
			{"repo":"b","principals":["a*b"],"capabilities":["repo:read"]},
			{"repo":"c","principals":["x"],"capabilities":["repo:read"]},
		],
	}`)
	for name, c := range map[string]struct {
		change func(*policy.Policy)
		ok     bool
	}{
		"add to a rule": {func(p *policy.Policy) { p.Combine[4].Principals = []string{"x", "w-*"} }, false},
		"add a rule": {func(p *policy.Policy) {
			p.Combine = append(p.Combine, policy.Rule{Repo: "d", Principals: []string{"w-*"}, Capabilities: []string{"repo:read"}})
		}, false},
		"remove from a rule":               {func(p *policy.Policy) { p.Combine[2].Principals = []string{"x"} }, false},
		"change a rule with one":           {func(p *policy.Policy) { p.Combine[2].Capabilities = []string{"repo:write"} }, false},
		"delete a rule with one":           {func(p *policy.Policy) { p.Combine = append(p.Combine[:2], p.Combine[3:]...) }, false},
		"remove a broken one from a rule":  {func(p *policy.Policy) { p.Combine = append(p.Combine[:3], p.Combine[4:]...) }, false},
		"add to a group":                   {func(p *policy.Policy) { p.Groups["plain"] = []string{"x", "w-*"} }, false},
		"new group":                        {func(p *policy.Policy) { p.Groups["new"] = []string{"w-*"} }, false},
		"remove from a group":              {func(p *policy.Policy) { p.Groups["bots"] = []string{"x"} }, false},
		"widen in a group":                 {func(p *policy.Policy) { p.Groups["bots"] = []string{"c*", "x"} }, false},
		"delete a group with one":          {func(p *policy.Policy) { delete(p.Groups, "bots") }, false},
		"remove a broken one from a group": {func(p *policy.Policy) { p.Groups["broken"] = nil }, false},
		"name a protected wildcard member": {func(p *policy.Policy) { p.Groups["plain"] = []string{"x", "op-1"} }, false},
		"rule for one":                     {func(p *policy.Policy) { p.Combine[4].Principals = []string{"op-1"} }, false},
		"rule for own group by wildcard":   {func(p *policy.Policy) { p.Combine[4].Principals = []string{"group:crew"} }, false},
		"other member next to a wildcard":  {func(p *policy.Policy) { p.Groups["bots"] = []string{"ci-*", "x", "y"} }, true},
		"unrelated rule":                   {func(p *policy.Policy) { p.Combine[4].Principals = []string{"y"} }, true},
		"name under a broken super admin":  {func(p *policy.Policy) { p.Groups["plain"] = []string{"x", "zed1"} }, true},
	} {
		next := old.Clone()
		c.change(next)
		if err := policy.CheckDelegated(t.Context(), nil, old, next, policy.CallerOf(mtls("onboarder"))); (err == nil) != c.ok || err != nil && !errors.Is(err, policy.ErrProtected) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
