package web

import (
	"path/filepath"
	"strings"
	"testing"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

// Delegated admins may not hand out rights that release code, also as far as
// that depends on the branches of existing repositories.
func TestPolicyAPI_ReleaseRights(t *testing.T) {
	st, repoDir := openTestStore(t), t.TempDir()
	k := &keyAPI{t: t, st: st, call: newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{Ports: testports.Repos(repoDir)}, log.Default())}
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

// Adding a member to a group counts as giving what the group has.
func TestPolicyAPI_ReleaseRightsByGroup(t *testing.T) {
	st, repoDir := openTestStore(t), t.TempDir()
	k := &keyAPI{t: t, st: st, call: newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}}, backend.BackendConfig{Ports: testports.Repos(repoDir)}, log.Default())}
	k.expect(201, "root", "POST", "/repos", `{"name":"odd"}`)
	runGit(t, filepath.Join(repoDir, "odd.git"), "symbolic-ref", "HEAD", "refs/heads/feat/main")
	c := &sharedPolicyClient{t, k.call}
	c.send(200, "root", "PUT", "", &policyv1.ReplacePolicyRequest{BaseRevision: proto.Int64(0), Draft: hujsonDraft(`{
		"groups": {"mergers": ["worker", "old"], "builders": ["worker"], "odd": ["worker"], "others": []},
		"combine": [
			{"repo": "*", "principals": ["ops"], "capabilities": ["policy:onboard"]},
			{"repo": "*", "principals": ["bot"], "capabilities": ["agent-key:manage"]},
			{"repo": "flow", "principals": ["group:mergers"], "capabilities": ["repo:read", "pr:merge"]},
			{"repo": "flow", "principals": ["group:builders"], "capabilities": ["repo:write"], "branches": ["feat/*", "agent/*"]},
			{"repo": "odd", "principals": ["group:odd"], "capabilities": ["repo:write"], "branches": ["feat/*"]}
		]}`)}, nil)

	refused := func(got string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Errorf("refusal without %q: %s", part, got)
			}
		}
	}
	// save adds a member through the shared policy.
	save := func(want int, group string) string {
		t.Helper()
		var current policyv1.GetPolicyResponse
		c.send(200, "ops", "GET", "", nil, &current)
		next := proto.CloneOf(current.GetSnapshot().GetPolicy())
		found := false
		for _, g := range next.Groups {
			if g.Name == group {
				g.Members, found = append(g.Members, "new"), true
			}
		}
		if !found {
			next.Groups = append(next.Groups, &policyv1.Group{Name: group, Members: []string{"new"}})
		}
		return c.send(want, "ops", "PUT", "", &policyv1.ReplacePolicyRequest{
			Draft: structuredDraft(next), BaseRevision: proto.Int64(current.GetSnapshot().GetRevision().GetRevision()),
		}, nil)
	}

	refused(k.expect(403, "ops", "PUT", "/policy/groups/mergers/members/new", ""), "mergers", "pr:merge")
	refused(save(403, "mergers"), "mergers", "pr:merge")
	refused(k.expect(403, "ops", "PUT", "/policy/groups/odd/members/new", ""), "odd", "the default branch")
	refused(save(403, "odd"), "odd", "the default branch")
	k.expect(200, "ops", "PUT", "/policy/groups/builders/members/new", "")
	save(200, "others")
	// The holders stay ordinary agents.
	k.expect(200, "ops", "PUT", "/policy/groups/others/members/worker", "")
	k.create("bot", "worker", `"repo:read"`, "")

	// Leaving needs no policy:admin, coming back does.
	k.expect(200, "ops", "DELETE", "/policy/groups/mergers/members/old", "")
	refused(k.expect(403, "ops", "PUT", "/policy/groups/mergers/members/old", ""), "mergers", "pr:merge")
	k.expect(200, "ops", "DELETE", "/policy/groups/mergers", "")
	refused(k.expect(403, "ops", "POST", "/policy/groups", `{"name":"mergers","members":["old"]}`), "mergers", "pr:merge")
	refused(save(403, "mergers"), "mergers", "pr:merge")
	k.expect(201, "root", "POST", "/policy/groups", `{"name":"mergers","members":["old"]}`)
}
