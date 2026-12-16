package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// What Flow does for each local worker: create a key for a new agent, let it
// work through a wildcard rule on every transport, and revoke the key.
func TestLocalWorkerKeys(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_BOOTSTRAP_ADMINS=root", "COMBINE_DEBUG=true"})
	root := d.APIClient(t, "root")
	root.CreateRepo(t, "app", false)
	workerRule := map[string]any{
		"repo": "app", "principals": []string{"local-worker-*"},
		"capabilities": []string{"repo:read", "repo:write"}, "branches": []string{"feat/*"},
	}
	doc := map[string]any{"combine": []any{
		workerRule,
		map[string]any{"repo": "*", "principals": []string{"local-worker-*"}, "capabilities": []string{"key:manage"}},
	}}
	if got := status(t, root, "PUT", "/api/v1/policy", doc); got != http.StatusOK {
		t.Fatalf("import = %d", got)
	}

	var secrets []string
	create := func(principal string, scopes ...string) (id, key string) {
		t.Helper()
		resp := root.DoRequest(t, "POST", "/api/v1/api-keys", map[string]any{"name": principal, "principal": principal, "scopes": scopes})
		defer resp.Body.Close()
		var out struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusCreated || out.Key == "" {
			t.Fatalf("create key for %s = %d, %v", principal, resp.StatusCode, err)
		}
		secrets = append(secrets, out.Key)
		return out.ID, out.Key
	}
	id, key := create("local-worker-wi-1", "repo:read", "repo:write", "key:manage")
	_, readOnly := create("local-worker-wi-2", "repo:read")
	_, outsider := create("remote-worker-wi-1", "repo:read", "repo:write")

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	overHTTP := func(key, branch string) bool {
		t.Helper()
		return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+key,
			"push", fmt.Sprintf("http://%s/app.git", d.HTTPAddr), "HEAD:refs/heads/"+branch)
	}
	if !overHTTP(key, "feat/http") {
		t.Error("HTTP push through the wildcard rule denied")
	}
	// Only the pre-receive hook knows the branch.
	if overHTTP(key, "main") {
		t.Error("the hook allowed a branch outside the rule")
	}
	if overHTTP(readOnly, "feat/scope") {
		t.Error("pushed without the repo:write scope")
	}
	if overHTTP(outsider, "feat/outsider") {
		t.Error("pushed with a name outside the wildcard")
	}

	pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	worker := harness.NewAPIClient(d.HTTPAddr, key)
	worker.AddKey(t, strings.TrimSpace(string(pub)))
	sshEnv := []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}
	overSSH := func(branch string) bool {
		t.Helper()
		return tryGit(t, dir, sshEnv, "push", fmt.Sprintf("ssh://127.0.0.1:%s/app", sshPort(d.SSHAddr)), "HEAD:refs/heads/"+branch)
	}
	if !overSSH("feat/ssh") {
		t.Error("SSH push through the wildcard rule denied")
	}
	if overSSH("main") {
		t.Error("the hook allowed a branch outside the rule over SSH")
	}

	bridge := startMCPBridge(t, "http://"+d.HTTPAddr, key)
	bridge.call(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	if got := bridge.callTool(t, "get_repo", map[string]any{"repo": "app"}); !strings.Contains(got, "app") {
		t.Errorf("mcp get_repo = %s", got)
	}

	if got := status(t, root, "DELETE", "/api/v1/api-keys/"+id, nil); got != http.StatusNoContent {
		t.Errorf("revoke = %d", got)
	}
	if got := status(t, root, "DELETE", "/api/v1/api-keys/"+id, nil); got != http.StatusNotFound {
		t.Errorf("revoke again = %d", got)
	}
	if overHTTP(key, "feat/revoked") || status(t, worker, "GET", "/api/v1/repos/app", nil) != http.StatusUnauthorized {
		t.Error("revoked key still works")
	}

	logged, err := os.ReadFile(d.StderrPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "API key created") || !strings.Contains(string(logged), "API key revoked") {
		t.Error("key changes are not logged")
	}
	for _, s := range secrets {
		if strings.Contains(string(logged), s) {
			t.Error("the daemon logged a plaintext key")
		}
	}

	// The offline commands apply the same rules.
	cli := func(args ...string) (string, error) {
		cmd := exec.Command(combineBin, args...)
		cmd.Env = append(append(scrubbedEnviron(), d.DataEnv()...), "COMBINE_BOOTSTRAP_ADMINS=root")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	file, tests := filepath.Join(t.TempDir(), "policy.json"), filepath.Join(t.TempDir(), "tests.json")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(tests, `{"tests":[
		{"name":"in","username":"w-1","repo":"app","capability":"repo:read","expect":"allow"},
		{"name":"out","username":"w-","repo":"app","capability":"repo:read","expect":"deny"}]}`)
	write(file, `{"combine":[{"repo":"app","principals":["w-*"],"capabilities":["repo:read"]}]}`)
	if out, err := cli("policy", "check", file, tests); err != nil || strings.Contains(out, "warning") {
		t.Errorf("policy check: %v\n%s", err, out)
	}
	if out, err := cli("admin", "policy", "import", file); err != nil {
		t.Errorf("offline import: %v\n%s", err, out)
	}
	write(file, `{"combine":[{"repo":"app","principals":["team:w-*"],"capabilities":["repo:read"]}]}`)
	if out, err := cli("policy", "check", file); err != nil || !strings.Contains(out, "matches nothing") {
		t.Errorf("policy check of a malformed wildcard: %v\n%s", err, out)
	}
	if out, err := cli("admin", "policy", "import", file); err == nil || !strings.Contains(out, "invalid wildcard") {
		t.Errorf("offline import of a malformed wildcard: %v\n%s", err, out)
	}
}
