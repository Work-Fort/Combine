package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// People sign in with the tokens that Pocket ID v2 issues. Their usernames must
// not reach anyone else's rights over any transport.
func TestUsernamesOfOthers(t *testing.T) {
	t.Parallel()
	const (
		boss = "5a0c1f0e-6b1d-4a6e-9f39-000000000001"
		kaz  = "5a0c1f0e-6b1d-4a6e-9f39-000000000002"
		eva  = "5a0c1f0e-6b1d-4a6e-9f39-000000000003"
		mal  = "5a0c1f0e-6b1d-4a6e-9f39-000000000004"
	)
	ca := harness.NewCA(t)
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_SUPER_ADMIN=" + boss + ",titular",
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	idToken := func(sub, username string) string { return d.SignJWT(sub, username, username, "id-token") }
	client := func(token string) *harness.APIClient { return harness.NewAPIClient(d.HTTPAddr, token) }
	agent := func(name string) *harness.APIClient {
		cert, key := ca.Issue(t, name)
		return harness.NewMTLSClient(mtlsAddr, ca.TLSConfig(t, cert, key))
	}
	expect := func(want int, who string, c *harness.APIClient, method, path string, body any) {
		t.Helper()
		if got := status(t, c, method, "/api/v1"+path, body); got != want {
			t.Errorf("%s: %s %s = %d, want %d", who, method, path, got, want)
		}
	}

	root := client(idToken(boss, "boss"))
	for _, name := range []string{"app", "bots"} {
		expect(201, "boss", root, "POST", "/repos", map[string]any{"name": name})
	}
	rw := []string{"repo:read", "repo:write"}
	expect(200, "boss", root, "PUT", "/policy", map[string]any{"combine": []any{
		map[string]any{"repo": "app", "principals": []string{"kazw", boss}, "capabilities": rw},
		map[string]any{"repo": "bots", "principals": []string{"local-worker-*", "late"}, "capabilities": rw},
		map[string]any{"repo": "*", "principals": []string{"*"}, "capabilities": []string{"key:manage"}},
	}})

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	pushes := 0
	push := func(token, repo string) bool {
		t.Helper()
		pushes++
		return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+token,
			"push", fmt.Sprintf("http://%s/%s.git", d.HTTPAddr, repo), fmt.Sprintf("HEAD:refs/heads/b%d", pushes))
	}
	// keys adds an API key and an SSH key to whoever c is.
	keys := func(c *harness.APIClient) (apiKey string, sshEnv []string) {
		t.Helper()
		resp := c.DoRequest(t, "POST", "/api/v1/user/tokens", map[string]any{"name": "k"})
		defer resp.Body.Close()
		var key struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&key); err != nil || key.Token == "" {
			t.Fatalf("create token: %d, %v", resp.StatusCode, err)
		}
		pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pub, err := os.ReadFile(pubPath)
		if err != nil {
			t.Fatal(err)
		}
		c.AddKey(t, strings.TrimSpace(string(pub)))
		return key.Token, []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}
	}
	pushSSH := func(env []string, repo string) bool {
		t.Helper()
		pushes++
		return tryGit(t, dir, env, "push", fmt.Sprintf("ssh://127.0.0.1:%s/%s", sshPort(d.SSHAddr), repo), fmt.Sprintf("HEAD:refs/heads/b%d", pushes))
	}

	// A person has the rights of their own username with every credential,
	// also after an access token, which does not name them.
	kazKey, kazSSH := keys(client(idToken(kaz, "kazw")))
	access := d.SignJWT(kaz, "", "", "")
	if !push(idToken(kaz, "kazw"), "app") || !push(access, "app") || !push(kazKey, "app") || !pushSSH(kazSSH, "app") {
		t.Error("a person lost the rights of their username")
	}
	if push(kazKey, "bots") {
		t.Error("a person pushed to the workers' repository")
	}

	// Changing to a name that the policy already has changes nothing.
	for _, name := range []string{"late", "local-worker-1"} {
		if push(idToken(kaz, name), "bots") || push(kazKey, "bots") || pushSSH(kazSSH, "bots") {
			t.Errorf("a person gained the rights of %s by taking the name", name)
		}
		if !push(idToken(kaz, name), "app") || !push(kazKey, "app") {
			t.Errorf("a person lost their stored username after claiming %s", name)
		}
	}

	// Names that are taken are refused with a reason.
	for _, name := range []string{"kazw", boss} {
		resp := client(idToken(eva, name)).DoRequest(t, "GET", "/api/v1/user", nil)
		var body map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != 403 || !strings.Contains(body["error"], "belongs to another identity") {
			t.Errorf("sign-in as %s = %d %v", name, resp.StatusCode, body)
		}
		if push(idToken(eva, name), "app") {
			t.Errorf("pushed as %s", name)
		}
	}

	// Workers' names only work for workers.
	evaKey, evaSSH := keys(client(idToken(eva, "local-worker-1")))
	if push(idToken(eva, "local-worker-1"), "bots") || push(evaKey, "bots") || pushSSH(evaSSH, "bots") {
		t.Error("a person pushed under a worker's name")
	}
	expect(200, "worker", agent("local-worker-2"), "GET", "/repos/bots", nil)

	// An agent gets its name back from a person who took it first.
	malKey, malSSH := keys(client(idToken(mal, "late")))
	late := agent("late")
	expect(200, "late", late, "GET", "/repos/bots", nil)
	var self struct {
		Subject string `json:"subject"`
	}
	getJSON(t, late, "/api/v1/user", &self)
	if self.Subject != "late" {
		t.Errorf("the agent is %q", self.Subject)
	}
	if push(idToken(mal, "late"), "bots") || push(malKey, "bots") || pushSSH(malSSH, "bots") {
		t.Error("a person pushed under an agent's name")
	}

	// Super admins are matched by subject only, and the daemon says so.
	var status struct {
		SuperAdmin bool   `json:"super_admin"`
		Note       string `json:"super_admin_note"`
	}
	titular := "5a0c1f0e-6b1d-4a6e-9f39-000000000005"
	getJSON(t, client(idToken(titular, "titular")), "/api/v1/user", &status)
	if status.SuperAdmin || !strings.Contains(status.Note, titular) {
		t.Errorf("listed by username: %+v", status)
	}
	d.Restart(t)
	logs, err := os.ReadFile(d.StderrPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logs), "--bootstrap-super-admin lists the username") {
		t.Error("no warning at startup")
	}

	// Super admins who were stored under an old username keep their rights.
	root = client(idToken(boss, "chief"))
	expect(200, "boss renamed", root, "GET", "/policy", nil)
}
