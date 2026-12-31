// SPDX-License-Identifier: Apache-2.0
package e2e

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// TestForgeDesiredAndDiff sets desired forge settings with the CLI and
// compares them with a fake GitHub, which Combine must only read.
func TestForgeDesiredAndDiff(t *testing.T) {
	t.Parallel()
	const token = "ghp_e2e_forge_token"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("Combine wrote to GitHub: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/repos/acme/app":
			_, _ = w.Write([]byte(`{"name":"app","full_name":"acme/app","default_branch":"main","description":"Old description",
				"homepage":null,"topics":["go"],"allow_merge_commit":true,"allow_squash_merge":true,"allow_rebase_merge":true,"delete_branch_on_merge":false}`))
		case "/repos/acme/app/rulesets":
			_, _ = w.Write([]byte(`[{"id":7,"name":"trunk","target":"branch","enforcement":"active"}]`))
		case "/repos/acme/app/rulesets/7":
			// Like GitHub without admin rights: no bypass_actors.
			_, _ = w.Write([]byte(`{"id":7,"name":"trunk","target":"branch","enforcement":"active",
				"conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},
				"rules":[{"type":"pull_request","parameters":{"required_approving_review_count":1}},{"type":"non_fast_forward"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	ca, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=kazw",
		"COMBINE_BOOTSTRAP_SUPER_ADMIN=uuid-boss",
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=github.com,127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + ca,
		"COMBINE_UPSTREAM_TOKEN_DIR=" + dir,
		"COMBINE_UPSTREAM_GITHUB_API_URL=" + srv.URL,
	})
	admin := d.APIClient(t, "kazw")
	setTokenFiles(t, admin, "acme="+tokenFile)
	expect := func(c *harness.APIClient, want int, method, path string, body any) string {
		t.Helper()
		resp := c.DoRequest(t, method, path, body)
		defer resp.Body.Close()
		var raw json.RawMessage
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, raw)
		}
		return string(raw)
	}
	admin.CreateRepo(t, "app", false)
	expect(admin, http.StatusOK, "PATCH", "/api/v1/repos/app/upstream", map[string]any{"upstream_url": "https://github.com/acme/app", "allow_trunk_push": true})
	// infra is a person in the admin group, which holds repo:forge_admin, and
	// not a super admin; boss is.
	expect(admin, http.StatusOK, "PUT", "/api/v1/policy", map[string]any{"groups": map[string]any{"admin": []string{"infra"}}, "combine": []map[string]any{
		{"repo": "*", "principals": []string{"group:admin"}, "capabilities": []string{"repo:forge_admin"}},
		{"repo": "*", "principals": []string{"lead"}, "capabilities": []string{"*"}, "branches": []string{"feat/*"}},
		{"repo": "app", "principals": []string{"lead"}, "capabilities": []string{"*"}},
	}})

	// Live settings, with bypass actors unknown rather than empty.
	if live := expect(admin, http.StatusOK, "GET", "/api/v1/repos/app/forge", nil); !strings.Contains(live, `"unknown":["bypass_actors"]`) || !strings.Contains(live, `"description":"Old description"`) {
		t.Errorf("live settings = %s", live)
	}

	userToken := func(user string) string {
		f := filepath.Join(dir, user+".token")
		if err := os.WriteFile(f, []byte(d.SignJWT("uuid-"+user, user, user, "user")), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	cli := func(user string, args ...string) (string, error) {
		cmd := exec.Command(combineBin, append(append([]string{"repos"}, args...), "--server-url", "http://"+d.HTTPAddr, "--token-file", userToken(user))...)
		cmd.Env = scrubbedEnviron()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	desiredFile := filepath.Join(dir, "forge.yaml")
	write := func(content string) {
		if err := os.WriteFile(desiredFile, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	desired := `settings:
  description: Managed by Combine
  merge_methods: [merge, rebase]
branch_rules:
  - name: trunk
    targets: ["~DEFAULT_BRANCH"]
    require_pull_request: true
    required_approvals: 1
    block_force_push: true
    bypass_actors:
      - {type: app, id: 777}
`
	write(desired)

	// A Lead with every capability on the repository may not set it.
	if out, err := cli("lead", "forge", "desired", "app", "--set-file", desiredFile); err == nil || !strings.Contains(out, "403") {
		t.Fatalf("lead set desired settings: %v\n%s", err, out)
	}
	// The lockout guard needs Combine's publish identity.
	if out, err := cli("infra", "forge", "desired", "app", "--set-file", desiredFile); err == nil || !strings.Contains(out, "forge_publish_identity") {
		t.Fatalf("set without a publish identity: %v\n%s", err, out)
	}
	// An admin may override the guard and set the bypass list of a trunk rule.
	if out, err := cli("infra", "forge", "desired", "app", "--set-file", desiredFile, "--allow-lockout", "--note", "first"); err != nil || !strings.Contains(out, "stored revision 1") {
		t.Fatalf("admin overriding the lockout guard: %v\n%s", err, out)
	}
	expect(admin, http.StatusOK, "PUT", "/api/v1/settings/forge_publish_identity", map[string]any{"value": "app:777"})
	write(strings.Replace(desired, "{type: app, id: 777}", "{type: app, id: 777}\n      - {type: team, id: 9}", 1))
	if out, err := cli("infra", "forge", "desired", "app", "--set-file", desiredFile); err != nil || !strings.Contains(out, "stored revision 2") {
		t.Fatalf("admin changing a trunk bypass list: %v\n%s", err, out)
	}
	var audit []struct {
		ActorName string `json:"actor_name"`
		Result    string `json:"result"`
		Detail    string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(expect(admin, http.StatusOK, "GET", "/api/v1/policy/audit", nil)), &audit); err != nil {
		t.Fatal(err)
	}
	var applied, overrides, bypasses int
	for _, a := range audit {
		if a.ActorName != "infra" || a.Result != "applied" {
			continue
		}
		applied++
		if strings.Contains(a.Detail, "allow_lockout") {
			overrides++
		}
		if strings.Contains(a.Detail, "bypass_actors") {
			bypasses++
		}
	}
	if applied != 2 || overrides != 1 || bypasses != 2 {
		t.Errorf("audit = %+v", audit)
	}

	out, err := cli("lead", "forge", "diff", "app")
	if err != nil {
		t.Fatalf("forge diff: %v\n%s", err, out)
	}
	for _, want := range []string{
		"settings.description", "differs",
		"settings.merge_methods",
		"branch_rules[trunk].bypass_actors", "unknown",
		"2 drifted, 1 unknown",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("diff output lacks %q:\n%s", want, out)
		}
	}

	var diff struct {
		Drifted int `json:"drifted"`
		Entries []struct {
			Path, Status string
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(expect(admin, http.StatusOK, "GET", "/api/v1/repos/app/forge/diff", nil)), &diff); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range diff.Entries {
		got[e.Path] = e.Status
	}
	for path, status := range map[string]string{
		"settings.description":                     "differs",
		"settings.merge_methods":                   "differs",
		"branch_rules[trunk].require_pull_request": "match",
		"branch_rules[trunk].required_approvals":   "match",
		"branch_rules[trunk].block_force_push":     "match",
		"branch_rules[trunk].bypass_actors":        "unknown",
	} {
		if got[path] != status {
			t.Errorf("%s = %q, want %q (diff %+v)", path, got[path], status, diff)
		}
	}

	if out, err := cli("lead", "forge", "history", "app"); err != nil || !strings.Contains(out, "first") || !strings.Contains(out, "infra") {
		t.Errorf("forge history: %v\n%s", err, out)
	}
}
