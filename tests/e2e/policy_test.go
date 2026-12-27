package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// tryGit runs git and reports whether it succeeded.
func tryGit(t *testing.T, dir string, env []string, args ...string) bool {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(scrubbedEnviron(), append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}, env...)...)
	out, err := cmd.CombinedOutput()
	t.Logf("git %s: %v\n%s", args[len(args)-1], err, out)
	return err == nil
}

func pushHTTP(t *testing.T, d *harness.Daemon, dir, user, repo, branch string) bool {
	t.Helper()
	token := d.SignJWT("uuid-"+user, user, user, "user")
	return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+token,
		"push", fmt.Sprintf("http://%s/%s.git", d.HTTPAddr, repo), "HEAD:refs/heads/"+branch)
}

func status(t *testing.T, c *harness.APIClient, method, path string, body any) int {
	t.Helper()
	resp := c.DoRequest(t, method, path, body)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode
}

func policyDoc(rules ...map[string]any) map[string]any {
	all := append([]map[string]any{
		{"repo": "*", "principals": []string{"group:admin"}, "capabilities": []string{"*"}},
	}, rules...)
	return map[string]any{"groups": map[string]any{"admin": []string{"kazw"}}, "combine": all}
}

var devRule = map[string]any{
	"repo": "app", "principals": []string{"dev"},
	"capabilities": []string{"repo:read", "repo:write"},
	"branches":     []string{"feat/*"},
}

// key:manage is global, so it only takes effect from a "*" rule.
var devKeyRule = map[string]any{"repo": "*", "principals": []string{"dev"}, "capabilities": []string{"key:manage"}}

// The pre-receive hook must follow database policy changes with no policy file
// and no daemon restart.
func TestPolicyBootstrapAndLivePreReceive(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_BOOTSTRAP_ADMINS=kazw"})
	admin, dev := d.APIClient(t, "kazw"), d.APIClient(t, "dev")

	// Empty database: default deny for everyone but the bootstrap admin.
	if got := status(t, dev, "POST", "/api/v1/repos", map[string]any{"name": "app"}); got != http.StatusForbidden {
		t.Fatalf("non-admin create on empty database = %d, want 403", got)
	}
	admin.CreateRepo(t, "app", false)
	if got := status(t, admin, "PUT", "/api/v1/policy", policyDoc(devRule)); got != http.StatusOK {
		t.Fatalf("bootstrap import = %d", got)
	}

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	if !pushHTTP(t, d, dir, "kazw", "app", "main") {
		t.Fatal("bootstrap admin push failed")
	}
	harness.GitAddCommit(t, dir, "b.txt", "b\n", "second")
	if pushHTTP(t, d, dir, "dev", "app", "main") {
		t.Fatal("push to main must be denied by pre-receive")
	}
	grant := map[string]any{"repo": "app", "principals": []string{"dev"}, "capabilities": []string{"repo:write"}, "branches": []string{"main"}}
	if got := status(t, admin, "POST", "/api/v1/policy/rules", grant); got != http.StatusCreated {
		t.Fatalf("grant = %d", got)
	}
	if !pushHTTP(t, d, dir, "dev", "app", "main") {
		t.Fatal("push to main must succeed right after the grant")
	}
}

// The same operations must give the same decisions from the policy file and
// from its database import, across REST, Git HTTP, Git SSH and pre-receive.
func TestPolicyFileImportParity(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "permissions.hujson")
	doc := `{
		// shared with sibling services
		"hive": {},
		"groups": {"admin": ["kazw"]},
		"combine": [
			{"repo": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"repo": "app", "principals": ["dev"], "capabilities": ["repo:read", "repo:write"], "branches": ["feat/*"]},
			{"repo": "*", "principals": ["dev"], "capabilities": ["key:manage"]},
		],
	}`
	if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_POLICY_FILE=" + file})
	admin := d.APIClient(t, "kazw")
	admin.CreateRepo(t, "app", false)
	admin.CreateRepo(t, "secret", false)

	keyDir := t.TempDir()
	pubPath, keyPath, err := harness.GenerateSSHKey(keyDir)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	d.APIClient(t, "dev").AddKey(t, strings.TrimSpace(string(pub)))
	sshEnv := []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	if !pushHTTP(t, d, dir, "kazw", "app", "main") {
		t.Fatal("seed push failed")
	}

	decisions := func(round string) map[string]any {
		harness.GitAddCommit(t, dir, round+".txt", round+"\n", round)
		dev := d.APIClient(t, "dev")
		sshURL := func(repo string) string {
			return fmt.Sprintf("ssh://127.0.0.1:%s/%s", sshPort(d.SSHAddr), repo)
		}
		return map[string]any{
			"rest get app":       status(t, dev, "GET", "/api/v1/repos/app", nil),
			"rest get secret":    status(t, dev, "GET", "/api/v1/repos/secret", nil),
			"rest delete app":    status(t, dev, "DELETE", "/api/v1/repos/app", nil),
			"http push main":     pushHTTP(t, d, dir, "dev", "app", "main"),
			"http push feat":     pushHTTP(t, d, dir, "dev", "app", "feat/http-"+round),
			"http push secret":   pushHTTP(t, d, dir, "dev", "secret", "feat/x"),
			"ssh push main":      tryGit(t, dir, sshEnv, "push", sshURL("app"), "HEAD:refs/heads/main"),
			"ssh push feat":      tryGit(t, dir, sshEnv, "push", sshURL("app"), "HEAD:refs/heads/feat/ssh-"+round),
			"ssh ls-remote deny": tryGit(t, dir, sshEnv, "ls-remote", sshURL("secret")),
		}
	}

	before := decisions("file")
	want := map[string]any{
		"rest get app": 200, "rest get secret": 403, "rest delete app": 403,
		"http push main": false, "http push feat": true, "http push secret": false,
		"ssh push main": false, "ssh push feat": true, "ssh ls-remote deny": false,
	}
	if !reflect.DeepEqual(before, want) {
		t.Fatalf("file decisions = %v\nwant %v", before, want)
	}

	// Import exactly what the daemon loaded from the file.
	resp := admin.DoRequest(t, "GET", "/api/v1/policy", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `"source":"file"`) {
		t.Fatalf("expected file source: %s", body)
	}
	var loaded struct {
		Policy json.RawMessage `json:"policy"`
	}
	if err := json.Unmarshal(body, &loaded); err != nil {
		t.Fatal(err)
	}
	if got := status(t, admin, "PUT", "/api/v1/policy", loaded.Policy); got != http.StatusOK {
		t.Fatalf("import = %d", got)
	}
	// The file is now ignored.
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if after := decisions("database"); !reflect.DeepEqual(after, before) {
		t.Fatalf("database decisions = %v\nfile decisions = %v", after, before)
	}
}

// A rule for every branch but the default one also holds over the API, where the
// server itself has to find the default branch in the files of the repository.
func TestPolicyNotDefaultBranchOverAPI(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_BOOTSTRAP_ADMINS=root"})
	root, dev := d.APIClient(t, "root"), d.APIClient(t, "dev")
	if got := status(t, root, "PUT", "/api/v1/policy", map[string]any{"combine": []any{
		map[string]any{"principals": []string{"dev"}, "grants": []any{
			map[string]any{"permission": "combine:repo:read", "scope": map[string]any{"repo": "app"}},
			map[string]any{"permission": "combine:pr:merge", "scope": map[string]any{"repo": "app", "branch": "!~DEFAULT_BRANCH"}},
		}},
	}}); got != http.StatusOK {
		t.Fatalf("set the policy = %d", got)
	}

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "first")
	root.CreateRepo(t, "app", true)
	for _, branch := range []string{"main", "next"} {
		if !pushHTTP(t, d, dir, "root", "app", branch) {
			t.Fatalf("root cannot push %s", branch)
		}
	}
	harness.GitAddCommit(t, dir, "b.txt", "b\n", "second")
	if !pushHTTP(t, d, dir, "root", "app", "feat/x") {
		t.Fatal("root cannot push feat/x")
	}
	for target, want := range map[string]int{"main": http.StatusForbidden, "next": http.StatusOK} {
		pr := root.CreatePullRequest(t, "app", "to "+target, "", "feat/x", target)
		path := fmt.Sprintf("/api/v1/repos/app/pulls/%v/merge", pr["number"])
		if got := status(t, dev, "POST", path, map[string]any{"merge_method": "merge"}); got != want {
			t.Errorf("dev merges into %s = %d, want %d", target, got, want)
		}
	}
}
