package policy

import "testing"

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
