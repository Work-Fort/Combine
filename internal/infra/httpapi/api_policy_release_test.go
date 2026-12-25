package web

import (
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// Delegated admins may not hand out rights that release code, also as far as
// that depends on the branches of existing repositories.
func TestPolicyAPI_ReleaseRights(t *testing.T) {
	st, repoDir := openTestStore(t), t.TempDir()
	k := &keyAPI{t: t, st: st, call: newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{RepoDir: repoDir}, log.Default())}
	pol, err := policy.Parse([]byte(`{"combine": [
		{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
		{"repo": "*", "principals": ["bot"], "capabilities": ["agent-key:manage"]},
		{"repo": "*", "principals": ["worker"], "capabilities": ["repo:admin", "pr:merge"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Save(t.Context(), st, pol, 0, "test", ""); err != nil {
		t.Fatal(err)
	}
	for name, head := range map[string]string{"plain": "master", "odd": "feat/main", "guarded": "master"} {
		k.expect(201, "root", "POST", "/repos", `{"name":"`+name+`"}`)
		runGit(t, filepath.Join(repoDir, name+".git"), "symbolic-ref", "HEAD", "refs/heads/"+head)
	}
	guarded, err := st.GetRepoByName(t.Context(), "guarded")
	if err != nil {
		t.Fatal(err)
	}
	guarded.UpstreamPublicBranches = []string{"master", "fix/stable-*"}
	if err := st.UpdateRepo(t.Context(), guarded); err != nil {
		t.Fatal(err)
	}

	rule := func(repo, capability, branches string) string {
		return `{"repo":"` + repo + `","principals":["new"],"capabilities":["` + capability + `"],"branches":[` + branches + `]}`
	}
	for _, c := range []struct {
		rule string
		// refusal is part of the answer, or empty if the rule is accepted.
		refusal string
	}{
		{rule("plain", "pr:merge", ``), "pr:merge"},
		{rule("plain", "repo:admin", ``), "repo:admin"},
		{rule("plain", "repo:write", ``), "work branches"},
		{rule("*", "repo:write", `"feat/*"`), "named repositories"},
		{rule("*", "webhook:admin", ``), "named repositories"},
		{rule("odd", "repo:write", `"feat/*"`), "the default branch"},
		{rule("o*", "repo:write", `"fix/*","feat/main"`), "the default branch"},
		{rule("guarded", "repo:write", `"fix/*"`), "a protected branch"},
		{rule("plain", "repo:write", `"feat/*","fix/*"`), ""},
		{rule("odd", "repo:write", `"fix/*"`), ""},
		{rule("guarded", "repo:write", `"feat/*"`), ""},
		{rule("new/*", "repo:write", `"feat/*"`), ""},
		{rule("plain", "webhook:admin", ``), ""},
		{rule("*", "repo:read", ``), ""},
	} {
		want := 201
		if c.refusal != "" {
			want = 403
		}
		if got := k.expect(want, "ops", "POST", "/policy/rules", c.rule); !strings.Contains(got, c.refusal) {
			t.Errorf("%s: %s", c.rule, got)
		}
	}
	// policy:admin may do all of it.
	k.expect(201, "root", "POST", "/policy/rules", rule("*", "repo:write", ``))
	k.expect(201, "root", "POST", "/policy/rules", rule("odd", "repo:write", `"feat/*"`))
	k.expect(403, "ops", "DELETE", "/policy/rules/2?expected_revision=9", "")

	// Flow can still create keys for workers with these rights.
	k.create("bot", "worker", `"repo:read"`, "")
}
