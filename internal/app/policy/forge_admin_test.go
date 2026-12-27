package policy

import (
	"errors"
	"testing"
)

func TestRepoForgeAdminIsAdminOnlyByDefault(t *testing.T) {
	pol, err := Parse([]byte(`{
  "groups": {"admin": ["alice"], "leads": ["lead"]},
  "combine": [
    {"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
    // A Lead with every capability on their project's repositories.
    {"repo": "work/*", "principals": ["group:leads"], "capabilities": ["*"]},
    {"repo": "*", "principals": ["branchy"], "capabilities": ["*"], "branches": ["feat/*"]},
    // Granted per repository by naming it.
    {"repo": "work/app", "principals": ["owner"], "capabilities": ["repo:read", "repo:forge_admin"]},
  ],
}`))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		user, repo string
		want       bool
	}{
		{"alice", "work/app", true},
		{"lead", "work/app", false},
		{"branchy", "work/app", false},
		{"owner", "work/app", true},
		{"owner", "work/other", false},
		{"nobody", "work/app", false},
	}
	for _, tc := range cases {
		if got := pol.Allows(Caller{Username: tc.user}, CapRepoForgeAdmin, tc.repo, ""); got != tc.want {
			t.Errorf("%s on %s: Allows(repo:forge_admin) = %t, want %t", tc.user, tc.repo, got, tc.want)
		}
	}
	// The Lead keeps every other capability.
	if !pol.Allows(Caller{Username: "lead"}, "repo:admin", "work/app", "") {
		t.Error("lead lost repo:admin")
	}
	// Scopes still narrow.
	if pol.Allows(Caller{Username: "owner", Scopes: []string{"repo:read"}}, CapRepoForgeAdmin, "work/app", "") {
		t.Error("a repo:read scoped key exercised repo:forge_admin")
	}
	// Bootstrap admins hold it.
	boot := pol.WithBootstrap(Bootstrap{Admins: []string{"root"}})
	if !boot.Allows(Caller{Username: "root"}, CapRepoForgeAdmin, "work/app", "") {
		t.Error("bootstrap admin denied repo:forge_admin")
	}
}

// repo:forge_admin is privileged: a delegated admin may neither grant it nor
// take it away, and its holders are protected.
func TestRepoForgeAdminIsPrivileged(t *testing.T) {
	old, err := Parse([]byte(`{
  "groups": {"admin": ["infra"], "owners": ["owner"], "team": []},
  "combine": [
    {"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
    {"repo": "*", "principals": ["group:admin"], "capabilities": ["repo:forge_admin"]},
    {"repo": "work/app", "principals": ["group:owners"], "capabilities": ["repo:forge_admin"]},
  ],
}`))
	if err != nil {
		t.Fatal(err)
	}
	ops := Caller{Username: "ops"}
	for name, change := range map[string]func(*Policy){
		"grant on a repo": func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "work/app", Principals: []string{"group:team"}, Capabilities: []string{CapRepoForgeAdmin}})
		},
		"grant on every repo": func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "*", Principals: []string{"lead"}, Capabilities: []string{"repo:read", CapRepoForgeAdmin}})
		},
		"revoke":              func(p *Policy) { p.Combine = p.Combine[:2] },
		"join a holder group": func(p *Policy) { p.Groups["owners"] = append(p.Groups["owners"], "lead") },
		"rule for a holder": func(p *Policy) {
			p.Combine = append(p.Combine, Rule{Repo: "a", Principals: []string{"owner"}, Capabilities: []string{"repo:read"}})
		},
	} {
		next := old.Clone()
		change(next)
		if err := CheckDelegated(t.Context(), nil, old, next, ops); !errors.Is(err, ErrProtected) {
			t.Errorf("%s: got %v, want ErrProtected", name, err)
		}
	}
	// Ordinary onboarding still works.
	next := old.Clone()
	next.Combine = append(next.Combine, Rule{Repo: "work/*", Principals: []string{"group:team"}, Capabilities: []string{"repo:write"}, Branches: []string{"feat/*"}})
	if err := CheckDelegated(t.Context(), nil, old, next, ops); err != nil {
		t.Errorf("onboarding: %v", err)
	}
	for who, want := range map[string]bool{"owner": true, "infra": true, "lead": false} {
		if got := old.NamesPrivileged(Caller{Subject: who, Username: who}); got != want {
			t.Errorf("NamesPrivileged(%s) = %t, want %t", who, got, want)
		}
	}
}

// Only people listed in super_admin and signed in as themselves are super
// admins; a human admin is not.
func TestRepoForgeAdminSuperAdminSplit(t *testing.T) {
	pol, err := Parse([]byte(`{
  "groups": {"admin": ["sub-adm", "sub-boss"], "super_admin": ["sub-boss"]},
  "combine": [{"repo": "*", "principals": ["group:admin"], "capabilities": ["repo:forge_admin"]}],
}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		c           Caller
		forge, root bool
	}{
		"human admin":         {Caller{Subject: "sub-adm", Username: "adm", Human: true}, true, false},
		"super admin":         {Caller{Subject: "sub-boss", Username: "boss", Human: true}, true, true},
		"super admin's key":   {Caller{Subject: "sub-boss", Username: "boss"}, true, false},
		"super admin, scoped": {Caller{Subject: "sub-boss", Username: "boss", Human: true, Scopes: []string{"repo:read"}}, false, false},
		"human, unlisted":     {Caller{Subject: "sub-x", Username: "x", Human: true}, false, false},
	} {
		if got := pol.Allows(tc.c, CapRepoForgeAdmin, "work/app", ""); got != tc.forge {
			t.Errorf("%s: Allows(repo:forge_admin) = %t, want %t", name, got, tc.forge)
		}
		if got := pol.IsSuperAdmin(tc.c); got != tc.root {
			t.Errorf("%s: IsSuperAdmin = %t, want %t", name, got, tc.root)
		}
	}
}
