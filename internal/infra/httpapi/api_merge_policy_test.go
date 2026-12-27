package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/tests/testports"
)

// mergePolicyEnv has repository 102, orbit, with pull request 7 from feature
// into main and upstream pull request 42, as the contract vectors expect. boss is
// a person and a super admin, adm a person who administers orbit, robot an agent
// with every right on it, and ops may only read it.
type mergePolicyEnv struct {
	t      *testing.T
	st     domain.Store
	router http.Handler
	forge  *fake.Forge
	path   string // of the Git repository
	repo   *domain.Repo
}

var orbitUpstream = domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "orbit"}

const vectorSHA = "1111111111111111111111111111111111111111"

func newMergePolicyEnv(t *testing.T, upstream bool, leads ...domain.ProjectLeadDirectory) *mergePolicyEnv {
	t.Helper()
	ctx := t.Context()
	e := &mergePolicyEnv{t: t, st: openTestStore(t), forge: fake.New()}
	e.forge.Put(orbitUpstream, forgetest.FixtureSettings(), forgetest.FixtureRules())
	pr := forgetest.FixturePRs(orbitUpstream)[0]
	pr.Number, pr.HeadSHA, pr.TargetBranch = 42, vectorSHA, "main"
	e.forge.PutPR(orbitUpstream, pr)
	for i := range 101 {
		if err := e.st.CreateRepo(ctx, &domain.Repo{Name: fmt.Sprintf("other-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	var hive domain.ProjectLeadDirectory
	if len(leads) > 0 {
		hive = leads[0]
	}
	e.router = newPolicyRouter(t, e.st, policy.Bootstrap{Admins: []string{"root"}, SuperAdmins: []string{"sub-boss"}, HiveTeams: hive != nil, Leads: hive},
		backend.BackendConfig{ProjectLeads: hive, Forge: e.forge, UpstreamAllowPrivate: true, Ports: testports.Repos(dir), GitRefFormat: domain.RefFormatFiles}, log.Default())
	e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [
		{"repo": "*", "principals": ["robot", "adm"], "capabilities": ["*"]},
		{"repo": "orbit", "principals": ["ops"], "capabilities": ["repo:read", "pr:read"]}]}`)
	e.want(http.StatusCreated, "robot", "POST", "/repos", `{"name":"orbit"}`)
	e.path = filepath.Join(dir, "orbit.git")

	work := filepath.Join(t.TempDir(), "work")
	e.git("", "init", "-q", "-b", "main", work)
	e.git(work, "commit", "-q", "--allow-empty", "-m", "base")
	e.git(work, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.git(work, "add", ".")
	e.git(work, "commit", "-q", "-m", "change")
	e.git(e.path, "fetch", "-q", work, "main:refs/heads/main", "feature:refs/heads/feature", "main:refs/heads/integ")
	e.git(e.path, "symbolic-ref", "HEAD", "refs/heads/main")

	for range 6 {
		e.want(http.StatusCreated, "robot", "POST", "/repos/orbit/pulls", `{"title":"t","source_branch":"feature","target_branch":"integ"}`)
	}
	e.want(http.StatusCreated, "robot", "POST", "/repos/orbit/pulls", `{"title":"t","source_branch":"feature","target_branch":"main"}`)
	if upstream {
		e.want(http.StatusOK, "robot", "PATCH", "/repos/orbit/upstream", `{"upstream_url":"https://github.com/acme/orbit"}`)
	}
	var err error
	if e.repo, err = e.st.GetRepoByName(ctx, "orbit"); err != nil || e.repo.ID != 102 {
		t.Fatalf("orbit = %+v, %v; the vectors need ID 102", e.repo, err)
	}
	return e
}

func (e *mergePolicyEnv) git(dir string, args ...string) string {
	e.t.Helper()
	cmd := exec.CommandContext(e.t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (e *mergePolicyEnv) call(user, method, path, body string) (int, string) {
	req := httptest.NewRequestWithContext(e.t.Context(), method, "/api/v1"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+user)
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (e *mergePolicyEnv) want(status int, user, method, path, body string) string {
	e.t.Helper()
	got, resp := e.call(user, method, path, body)
	if got != status {
		e.t.Errorf("%s %s %s %s = %d, want %d: %s", user, method, path, body, got, status, resp)
	}
	return resp
}

// set sets the policy as a person who administers the repository.
func (e *mergePolicyEnv) set(p commonv1.MergePolicy) {
	e.t.Helper()
	repo, err := e.st.GetRepoByID(e.t.Context(), e.repo.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	e.want(http.StatusOK, "adm", "PUT", mergePolicyPath, fmt.Sprintf(`{"merge_policy":%q,"expected_revision":"%d"}`, p, repo.MergeCeilingRevision))
}

const mergePolicyPath = "/provisioning/repos/102/merge-policy"

// wantNothingMerged checks that main, the pull requests and the forge are as
// they were.
func (e *mergePolicyEnv) wantNothingMerged(main string) {
	e.t.Helper()
	if got := e.git(e.path, "rev-parse", "main"); got != main {
		e.t.Errorf("main moved from %s to %s", main, got)
	}
	pr, err := e.st.GetPullRequestByNumber(e.t.Context(), e.repo.ID, 7)
	if err != nil || pr.Status != domain.PullRequestStatusOpen {
		e.t.Errorf("pull request 7 = %+v, %v", pr, err)
	}
	if got := e.forge.PRMerges(orbitUpstream, 42); len(got) != 0 {
		e.t.Errorf("merged on the forge: %+v", got)
	}
}

type contractStep struct {
	Caller  string          `json:"caller"`
	Route   string          `json:"route"`
	Request json.RawMessage `json:"request"`
	// Message is what a step sends that isn't a call.
	Message json.RawMessage `json:"message"`
	Expect  struct {
		HTTPStatus int             `json:"http_status"`
		Response   json.RawMessage `json:"response"`
	} `json:"expect"`
}

// contractVector returns the steps of a vector of Proto's contract-tests.
func contractVector(t *testing.T, id string) []contractStep {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatalf("find Proto: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "project_provisioning.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Vectors []struct {
			ID    string         `json:"id"`
			Steps []contractStep `json:"steps"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, v := range file.Vectors {
		if v.ID == id {
			return v.Steps
		}
	}
	t.Fatalf("no vector %s", id)
	return nil
}

// The steps of the vectors that are on routes Combine has. The steps on
// /workflow-actions stand for the same rule on those routes.
func TestMergePolicyContractVectors(t *testing.T) {
	for id, c := range map[string]struct {
		policy commonv1.MergePolicy
		user   string // for the vector's caller
		steps  int    // on existing routes
	}{
		"merge-human-only-ceiling":             {commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY, "robot", 1},
		"upstream-only-no-merge-or-trunk-push": {commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY, "boss", 1},
	} {
		t.Run(id, func(t *testing.T) {
			e := newMergePolicyEnv(t, id != "merge-human-only-ceiling")
			// Every right there is, as the vectors say.
			e.want(http.StatusOK, "root", "PUT", "/policy", `{"combine": [
				{"repo": "*", "principals": ["robot", "adm", "boss"], "capabilities": ["*"]}]}`)
			e.set(c.policy)
			main, ran := e.git(e.path, "rev-parse", "main"), 0
			for _, step := range contractVector(t, id) {
				method, path, _ := strings.Cut(step.Route, " ")
				if strings.Contains(path, "/workflow-actions/") {
					continue
				}
				ran++
				got := e.want(step.Expect.HTTPStatus, c.user, method, strings.TrimPrefix(path, "/api/v1"), string(step.Request))
				var gotErr, wantErr combinev1.ApiError
				if err := wire.Unmarshal([]byte(got), &gotErr); err != nil {
					t.Fatal(err)
				}
				if err := wire.Unmarshal(step.Expect.Response, &wantErr); err != nil {
					t.Fatal(err)
				}
				if !proto.Equal(&gotErr, &wantErr) {
					t.Errorf("%s = %v, want %v", step.Route, &gotErr, &wantErr)
				}
			}
			if ran != c.steps {
				t.Errorf("ran %d steps, want %d", ran, c.steps)
			}
			e.wantNothingMerged(main)
		})
	}

	// merge-policy-is-no-grant has no step on an existing route: the same rule on
	// the two merge routes and the publish route.
	t.Run("merge-policy-is-no-grant", func(t *testing.T) {
		e := newMergePolicyEnv(t, true)
		main := e.git(e.path, "rev-parse", "main")
		for _, p := range []commonv1.MergePolicy{commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY} {
			e.set(p)
			for path, body := range map[string]string{
				"/repos/orbit/pulls/7/merge":         `{"merge_method":"merge"}`,
				"/repos/orbit/upstream/prs/42/merge": `{"head_sha":"` + vectorSHA + `"}`,
				"/repos/orbit/upstream/publish":      `{"branch":"main"}`,
			} {
				if resp := e.want(http.StatusForbidden, "ops", "POST", path, body); strings.Contains(resp, "merge_policy_denied") {
					t.Errorf("%s: refused by the policy, not for the missing right: %s", path, resp)
				}
			}
		}
		e.wantNothingMerged(main)
	})
}

func TestMergePolicyLocalMerge(t *testing.T) {
	e := newMergePolicyEnv(t, false)
	main, head := e.git(e.path, "rev-parse", "main"), e.git(e.path, "rev-parse", "feature")
	merge := func(status int, user string, number int, sha, contains string) {
		t.Helper()
		body := `{"merge_method":"merge"}`
		if sha != "" {
			body = `{"merge_method":"merge","expected_head_sha":"` + sha + `"}`
		}
		if resp := e.want(status, user, "POST", "/repos/orbit/pulls/"+strconv.Itoa(number)+"/merge", body); !strings.Contains(resp, contains) {
			t.Errorf("%s merges %d: %s, want %q", user, number, resp, contains)
		}
	}
	const denied = `"code":"merge_policy_denied"`

	e.set(commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY)
	for _, user := range []string{"robot", "adm", "boss"} {
		merge(403, user, 7, head, denied)
		merge(403, user, 1, head, denied)
	}

	// As a later version of Combine might store.
	if err := e.st.SetMergeCeiling(t.Context(), domain.MergeCeilingChange{RepoID: 102, Ceiling: 9, ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	merge(403, "adm", 7, head, denied)
	if resp := e.want(200, "ops", "GET", mergePolicyPath, ""); !strings.Contains(resp, `"merge_policy":9`) {
		t.Errorf("unknown policy = %s", resp)
	}
	if resp := e.want(200, "ops", "GET", "/repos/orbit", ""); !strings.Contains(resp, `"merge_policy":9`) {
		t.Errorf("unknown policy = %s", resp)
	}
	e.want(200, "ops", "GET", "/repos", "")

	e.set(commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY)
	merge(403, "robot", 7, head, denied)
	merge(403, "root", 7, head, denied) // holds every right, but no proof of a person
	merge(400, "adm", 7, "", `"code":"invalid_request"`)
	merge(400, "adm", 7, "feature", `"code":"invalid_request"`)
	merge(409, "adm", 7, vectorSHA, `"head_sha":"`+head+`"`)
	e.wantNothingMerged(main)
	merge(200, "robot", 1, head, `"merged"`) // not into the main branch
	merge(200, "adm", 7, head, `"merged"`)
	if e.git(e.path, "rev-parse", "main") == main {
		t.Error("main didn't move")
	}
}

func TestMergePolicyRoutes(t *testing.T) {
	e := newMergePolicyEnv(t, false)
	const human = `{"merge_policy":"MERGE_POLICY_HUMAN_ONLY","expected_revision":"0"}`
	refused := func(status int, code, user, method, path, body string) {
		t.Helper()
		resp := e.want(status, user, method, path, body)
		var got commonv1.ProvisioningError
		if err := wire.Unmarshal([]byte(resp), &got); err != nil || got.Code.String() != "PROVISIONING_ERROR_CODE_"+code || got.Message == "" {
			t.Errorf("%s %s %s = %s (%v), want %s", user, method, body, resp, err, code)
		}
	}
	read := func(user string) *combinev1.RepoMergePolicy {
		t.Helper()
		var got combinev1.RepoMergePolicy
		if err := wire.Unmarshal([]byte(e.want(200, user, "GET", mergePolicyPath, "")), &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}

	if got := read("ops"); got.RepoId != "102" || got.MergePolicy != 0 || got.Revision != 0 || got.UpdatedAt != nil {
		t.Errorf("before it is set: %v", got)
	}
	if resp := e.want(200, "ops", "GET", "/repos/orbit", ""); strings.Contains(resp, "merge_policy") || !strings.Contains(resp, `"id":"102"`) {
		t.Errorf("repository without a policy = %s", resp)
	}
	for _, path := range []string{"/provisioning/repos/999/merge-policy", "/provisioning/repos/orbit/merge-policy", "/provisioning/repos/0102/merge-policy"} {
		refused(403, "DELEGATION_DENIED", "adm", "GET", path, "")
		refused(403, "DELEGATION_DENIED", "adm", "PUT", path, human)
	}
	refused(403, "DELEGATION_DENIED", "kazw", "GET", mergePolicyPath, "")

	// An agent with every right, callers that prove nothing, and a person without
	// the right.
	for _, user := range []string{"robot", "root", "ops", "kazw"} {
		refused(403, "DELEGATION_DENIED", user, "PUT", mergePolicyPath, human)
	}
	const rules = `{"combine": [{"repo": "*", "principals": ["robot"%s], "capabilities": ["*"]}, {"repo": "orbit", "principals": ["ops", "adm"], "capabilities": ["repo:read", "repo:write", "pr:merge"]}]}`
	e.want(200, "root", "PUT", "/policy", fmt.Sprintf(rules, ""))
	refused(403, "DELEGATION_DENIED", "adm", "PUT", mergePolicyPath, human)
	e.want(200, "root", "PUT", "/policy", fmt.Sprintf(rules, `, "adm"`))
	for _, body := range []string{
		``, `{`, `{}`, `{"expected_revision":"0"}`, `{"merge_policy":"MERGE_POLICY_UNSPECIFIED","expected_revision":"0"}`,
		`{"merge_policy":"MERGE_POLICY_ANYONE","expected_revision":"0"}`, `{"merge_policy":9,"expected_revision":"0"}`,
	} {
		refused(400, "INVALID_CONTEXT", "adm", "PUT", mergePolicyPath, body)
	}
	refused(409, "POLICY_REVISION_STALE", "adm", "PUT", mergePolicyPath, `{"merge_policy":"MERGE_POLICY_HUMAN_ONLY"}`)
	refused(409, "POLICY_REVISION_STALE", "adm", "PUT", mergePolicyPath, `{"merge_policy":"MERGE_POLICY_HUMAN_ONLY","expected_revision":"1"}`)
	if got := read("ops"); got.Revision != 0 {
		t.Errorf("a refused call changed the policy: %v", got)
	}

	resp := e.want(200, "adm", "PUT", mergePolicyPath, human)
	if !strings.Contains(resp, `"merge_policy":"MERGE_POLICY_HUMAN_ONLY"`) || !strings.Contains(resp, `"revision":"1"`) || !strings.Contains(resp, `"updated_at":"`) {
		t.Errorf("set = %s", resp)
	}
	refused(409, "POLICY_REVISION_STALE", "adm", "PUT", mergePolicyPath, human)
	if got := read("ops"); got.MergePolicy != commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY || got.Revision != 1 {
		t.Errorf("policy = %v", got)
	}

	// The repository shows it, and its settings can't change it.
	for _, path := range []string{"/repos/orbit", "/repos"} {
		if resp := e.want(200, "ops", "GET", path, ""); !strings.Contains(resp, `"merge_policy":"MERGE_POLICY_HUMAN_ONLY","merge_policy_revision":1`) {
			t.Errorf("GET %s = %s", path, resp)
		}
	}
	e.want(200, "robot", "PATCH", "/repos/orbit", `{"description":"x","allow_squash_merge":true,"merge_policy":"MERGE_POLICY_LEAD_APPROVES"}`)
	if got := read("ops"); got.MergePolicy != commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY || got.Revision != 1 {
		t.Errorf("policy after an edit of the repository = %v", got)
	}
}
