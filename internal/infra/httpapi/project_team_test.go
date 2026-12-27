package web

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestProjectTeamAPI(t *testing.T) {
	st := openTestStore(t)
	dir := t.TempDir()
	call := newPolicyAPIWith(t, st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true, Git: git.NewRepositories(dir)}, backend.BackendConfig{Ports: testports.Repos(dir)}, log.New(io.Discard))
	expect := func(want int, user, method, path, body, contains string) string {
		t.Helper()
		got, resp := call(user, method, path, body)
		if got != want || !strings.Contains(resp, contains) {
			t.Errorf("%s %s %s %s = %d, want %d containing %q: %s", user, method, path, body, got, want, contains, resp)
		}
		return resp
	}
	members := []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "robot"}}}
	if err := st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{{ID: "t1", Slug: "eng", Members: members, Projects: []domain.TeamProject{{ID: "prj_1"}}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../../docs/policy/team-access.hujson")
	if err != nil {
		t.Fatal(err)
	}
	expect(200, "root", "PUT", "/policy", string(doc), "")
	for _, name := range []string{"org/app", "org/free"} {
		expect(201, "root", "POST", "/repos", `{"name":"`+name+`","private":true}`, "")
	}
	repo, err := st.GetRepoByName(t.Context(), "org/app")
	if err != nil {
		t.Fatal(err)
	}
	expect(403, "robot", "GET", "/repos/org/app", "", "")
	if err := st.SetRepoProject(t.Context(), repo.ID, "prj_1"); err != nil {
		t.Fatal(err)
	}

	list := expect(200, "robot", "GET", "/repos", "", `"name":"org/app"`)
	if strings.Contains(list, "org/free") {
		t.Errorf("the list has a repository without a project: %s", list)
	}
	if list := expect(200, "bot", "GET", "/repos", "", ""); strings.Contains(list, "org/") {
		t.Errorf("someone in no team sees %s", list)
	}
	expect(403, "bot", "GET", "/repos/org/app", "", "")
	expect(403, "robot", "GET", "/repos/org/free", "", "")
	expect(403, "robot", "PATCH", "/repos/org/app", `{"description":"x"}`, "")
	expect(403, "robot", "DELETE", "/repos/org/app", "", "")
	expect(403, "robot", "PATCH", "/repos/org/app/upstream", `{}`, "")
	expect(403, "robot", "POST", "/repos/org/app/sync", `{}`, "")
	// The older route still needs repo:admin, also for a name that is taken.
	expect(403, "robot", "POST", "/repos", `{"name":"org/new"}`, "")
	expect(403, "robot", "POST", "/repos", `{"name":"org/app"}`, "")
	expect(403, "robot", "POST", "/repos/import", `{"name":"org/new","upstream_url":"https://git.example.test/a/b"}`, "")

	// The editor learns about the new forms, and eval knows them.
	expect(200, "root", "GET", "/policy/shared/capabilities", "", "combine:repo:create")
	expect(200, "root", "GET", "/policy/shared/capabilities", "", "!~DEFAULT_BRANCH")
	expect(200, "root", "POST", "/policy/shared/eval", `{"principal":"robot","permission":"combine:repo:read","resource":{"repo":"org/app"}}`, `"allowed":true`)
	expect(200, "root", "POST", "/policy/shared/eval", `{"principal":"robot","permission":"combine:repo:read","resource":{"repo":"org/free"}}`, `"no_grant"`)
	expect(200, "root", "POST", "/policy/check", `{"subject":"robot","kind":"agent","capability":"repo:read","repo":"org/app"}`, `"allowed":true`)
}

// Even a team rule with every right doesn't get a member past the merge policy.
func TestProjectTeamMergePolicy(t *testing.T) {
	e := newMergePolicyEnv(t, true)
	e.router = newPolicyRouter(t, e.st, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true, Git: git.NewRepositories(filepath.Dir(e.path))},
		backend.BackendConfig{Forge: e.forge, UpstreamAllowPrivate: true, Ports: testports.Repos(filepath.Dir(e.path)), GitRefFormat: domain.RefFormatFiles}, log.New(io.Discard))
	members := []domain.TeamMember{{Principal: domain.Principal{Kind: domain.PrincipalAgent, ID: "robot"}}}
	if err := e.st.ReplaceTeamDirectory(t.Context(), "e", []domain.Team{{ID: "t1", Slug: "eng", Members: members, Projects: []domain.TeamProject{{ID: "prj_1"}}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	e.want(200, "root", "PUT", "/policy", `{"combine": [{"repo": "self", "principals": ["*"], "capabilities": ["*"]}]}`)
	main, head := e.git(e.path, "rev-parse", "main"), e.git(e.path, "rev-parse", "feature")
	merge := func(number string) (string, string) {
		return "/repos/orbit/pulls/" + number + "/merge", `{"merge_method":"merge","expected_head_sha":"` + head + `"}`
	}
	path, body := merge("1")
	e.want(403, "robot", "POST", path, body) // no project yet
	if err := e.st.SetRepoProject(t.Context(), e.repo.ID, "prj_1"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetMergeCeiling(t.Context(), domain.MergeCeilingChange{RepoID: e.repo.ID, Ceiling: domain.MergeCeilingHuman, At: time.Now()}); err != nil {
		t.Fatal(err)
	}

	if resp := e.want(200, "robot", "GET", "/repos/orbit", ""); !strings.Contains(resp, `"id":"102"`) || !strings.Contains(resp, `"project_id":"prj_1"`) ||
		!strings.Contains(resp, `"merge_policy":"MERGE_POLICY_HUMAN_ONLY","merge_policy_revision":1`) {
		t.Errorf("repository = %s", resp)
	}
	e.want(200, "robot", "POST", path, body) // not into the main branch: the team has the right
	path, body = merge("7")
	for path, body := range map[string]string{
		path:                                 body,
		"/repos/orbit/upstream/prs/42/merge": `{"head_sha":"` + vectorSHA + `"}`,
		"/repos/orbit/upstream/publish":      `{"branch":"main"}`,
	} {
		if resp := e.want(403, "robot", "POST", path, body); !strings.Contains(resp, `"code":"merge_policy_denied"`) {
			t.Errorf("%s: refused for another reason: %s", path, resp)
		}
	}
	e.want(403, "robot", "PUT", mergePolicyPath, `{"merge_policy":"MERGE_POLICY_LEAD_APPROVES","expected_revision":"1"}`)
	e.wantNothingMerged(main)
}
