package policy

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func TestSharedCapabilitiesDescribeEveryKnownCapability(t *testing.T) {
	resp := SharedCapabilities()
	if resp.GetService() != "combine" {
		t.Errorf("service = %q", resp.GetService())
	}
	keys := map[string]bool{}
	for _, k := range resp.GetScopeKeys() {
		if k.GetLabel() == "" || k.GetDescription() == "" || k.GetValueSyntax() != "glob" {
			t.Errorf("incomplete scope key %v", k)
		}
		keys[k.GetKey()] = true
	}

	var aliases, privileged []string
	for _, c := range resp.GetCapabilities() {
		if len(c.GetAliases()) != 1 || c.GetName() != "combine:"+c.GetAliases()[0] || strings.Count(c.GetName(), ":") != 2 {
			t.Errorf("name %q with aliases %q", c.GetName(), c.GetAliases())
			continue
		}
		if c.GetLabel() == "" || c.GetDescription() == "" || c.GetCategory() == "" {
			t.Errorf("incomplete capability %v", c)
		}
		for _, k := range c.GetScopeKeys() {
			if !keys[k] {
				t.Errorf("%s has the undeclared scope key %q", c.GetName(), k)
			}
		}
		aliases = append(aliases, c.GetAliases()[0])
		if c.GetPrivileged() {
			privileged = append(privileged, c.GetAliases()[0])
		}
	}
	slices.Sort(aliases)
	if want := slices.Sorted(maps.Keys(KnownCapabilities)); !slices.Equal(aliases, want) {
		t.Errorf("capabilities = %q, want %q", aliases, want)
	}

	// In a team with a project, because CapRepoCreate is for those alone.
	u := Caller{Subject: "u", Username: "u", Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "u"}}
	teams := NewTeams(true, domain.TeamDirectory{CheckedAt: time.Now(), Teams: []domain.Team{{
		ID: "t", Slug: "t", Members: []domain.TeamMember{{Principal: u.Principal}}, Projects: []domain.TeamProject{{ID: "p"}},
	}}}, domain.TeamSyncSettings{StaleAfter: time.Hour})

	// Explicit-only are exactly those that "*" gives in no rule.
	star := mustParse(t, `{"combine": [{"repo": "*", "principals": ["u"], "capabilities": ["*"]}]}`).WithTeams(teams)
	for _, c := range resp.GetCapabilities() {
		if got, want := c.GetExplicitOnly(), !star.Allows(u, c.GetAliases()[0], "r", ""); got != want || got && !c.GetPrivileged() {
			t.Errorf("%s explicit_only = %t, want %t; privileged = %t", c.GetName(), got, want, c.GetPrivileged())
		}
	}

	// Privileged are exactly those that "*" does not give in a scoped rule.
	scoped, err := Parse([]byte(`{"combine": [{"repo": "*", "principals": ["u"], "capabilities": ["*"], "branches": ["b"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	scoped = scoped.WithTeams(teams)
	for c := range KnownCapabilities {
		if got, want := slices.Contains(privileged, c), !scoped.Allows(u, c, "r", "b"); got != want {
			t.Errorf("%s privileged = %t, want %t", c, got, want)
		}
	}
}

func TestSharedGrants(t *testing.T) {
	for _, c := range []struct {
		name, rule string
		want       []string
	}{
		{
			"unscoped star stays", `"repo": "*", "capabilities": ["*", "bundle:act-for-user"]`,
			[]string{"*", "combine:bundle:act-for-user"},
		},
		{
			"unscoped", `"repo": "*", "capabilities": ["repo:read", "policy:admin", "bundle:upload"]`,
			[]string{"combine:repo:read", "combine:policy:admin", "combine:bundle:upload"},
		},
		{"star on one repository", `"repo": "flow", "capabilities": ["repo:read", "*"]`, []string{
			"combine:repo:read repo=flow", "combine:repo:write repo=flow", "combine:repo:admin repo=flow", "combine:repo:create repo=flow",
			"combine:pr:read repo=flow", "combine:pr:write repo=flow", "combine:pr:merge repo=flow",
			"combine:issue:read repo=flow", "combine:issue:write repo=flow", "combine:webhook:admin repo=flow",
		}},
		{"star on branches", `"repo": "*", "capabilities": ["*"], "branches": ["*"]`, []string{
			"combine:repo:read", "combine:repo:write branch=*", "combine:repo:admin", "combine:repo:create",
			"combine:pr:read", "combine:pr:write branch=*", "combine:pr:merge branch=*",
			"combine:issue:read", "combine:issue:write", "combine:webhook:admin", "combine:key:manage",
		}},
		{"branches", `"repo": "flow*", "capabilities": ["repo:write", "repo:read"], "branches": ["feat/*", "fix/*"]`, []string{
			"combine:repo:write branch=feat/* repo=flow*", "combine:repo:write branch=fix/* repo=flow*",
			"combine:repo:read repo=flow*",
		}},
		{
			"named forge admin", `"repo": "flow", "capabilities": ["repo:forge_admin"]`,
			[]string{"combine:repo:forge_admin repo=flow"},
		},
		{"web apps", `"repo": "bundle:prj_1/*", "capabilities": ["bundle:upload", "bundle:read", "bundle:promote"]`, []string{
			"combine:bundle:upload bundle=prj_1/*", "combine:bundle:read bundle=prj_1/*", "combine:bundle:promote bundle=prj_1/*",
		}},
		{
			"web apps by suffix", `"repo": "*/app_1", "capabilities": ["bundle:upload", "repo:read"]`,
			[]string{"combine:bundle:upload bundle=*/app_1", "combine:repo:read repo=*/app_1"},
		},
		{"both repositories and web apps", `"repo": "b*", "capabilities": ["repo:read", "bundle:read"]`, []string{
			"combine:repo:read repo=b*", "combine:bundle:read bundle=*",
		}},
		{
			"one of both", `"repo": "{flow,bundle:prj_2/*}", "capabilities": ["repo:write", "bundle:promote"], "branches": ["x"]`,
			[]string{"combine:repo:write branch=x repo={flow,bundle:prj_2/*}", "combine:bundle:promote bundle=prj_2/*"},
		},
		{
			"upload on a repository never applies", `"repo": "prj_1/*", "capabilities": ["bundle:upload"]`,
			[]string{"combine:bundle:upload repo=prj_1/*"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := Parse([]byte(`{"combine": [{"principals": ["u"], ` + c.rule + `}]}`))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, g := range p.Shared().GetRules()[0].GetGrants() {
				s := g.GetPermission()
				for _, k := range slices.Sorted(maps.Keys(g.GetScope())) {
					s += " " + k + "=" + g.GetScope()[k]
				}
				got = append(got, s)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("grants =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(c.want, "\n"))
			}
		})
	}
}
