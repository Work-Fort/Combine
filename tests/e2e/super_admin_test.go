package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

func getJSON(t *testing.T, c *harness.APIClient, path string, out any) {
	t.Helper()
	resp := c.DoRequest(t, "GET", path, nil)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, body)
	}
}

// A super admin outranks policy:admin holders and the policy itself, on every
// transport, but only when signed in as a person.
func TestSuperAdmin(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_SUPER_ADMIN=uuid-kazw",
		"COMBINE_BOOTSTRAP_ADMINS=infra",
	})
	kaz, infra := d.APIClient(t, "kazw"), d.APIClient(t, "infra")
	// A token the issuer marks as an agent's, with the super admin's subject.
	impostor := harness.NewAPIClient(d.HTTPAddr, d.SignJWT("uuid-kazw", "kazw", "kazw", "agent"))
	expect := func(want int, who string, c *harness.APIClient, method, path string, body any) {
		t.Helper()
		if got := status(t, c, method, "/api/v1"+path, body); got != want {
			t.Errorf("%s: %s %s = %d, want %d", who, method, path, got, want)
		}
	}
	doc := func(super ...string) map[string]any {
		return map[string]any{
			"groups": map[string]any{"super_admin": super, "ops": []string{}},
			"combine": []any{
				map[string]any{"repo": "*", "principals": []string{"dev"}, "capabilities": []string{"key:manage"}},
			},
		}
	}

	// Empty database: the super admin works, an agent with the subject does not.
	expect(403, "impostor", impostor, "POST", "/repos", map[string]any{"name": "app"})
	expect(201, "kazw", kaz, "POST", "/repos", map[string]any{"name": "app"})

	// --bootstrap-admin still holds policy:admin, but not over super admins.
	expect(403, "infra", infra, "PUT", "/policy", doc("uuid-infra"))
	expect(200, "infra", infra, "PUT", "/policy", map[string]any{}) // revision 1
	expect(403, "infra", infra, "POST", "/policy/groups", map[string]any{"name": "super_admin"})
	expect(200, "kazw", kaz, "PUT", "/policy", doc("uuid-kazw"))        // revision 2
	expect(200, "kazw", kaz, "PUT", "/policy", doc("uuid-kazw", "ann")) // revision 3
	expect(403, "infra", infra, "PUT", "/policy/groups/super_admin/members/infra", nil)
	expect(403, "infra", infra, "DELETE", "/policy/groups/super_admin/members/ann", nil)
	expect(403, "infra", infra, "DELETE", "/policy/groups/super_admin", nil)
	expect(403, "infra", infra, "PUT", "/policy", doc("uuid-infra"))
	expect(403, "infra", infra, "POST", "/policy/rollback", map[string]any{"revision": 1})
	expect(403, "infra", infra, "POST", "/policy/rollback", map[string]any{"revision": 2})
	expect(403, "impostor", impostor, "PUT", "/policy", doc("uuid-kazw"))
	expect(200, "infra", infra, "PUT", "/policy/groups/ops/members/bot", nil)

	// Known agents cannot be listed.
	agent := harness.NewAPIClient(d.HTTPAddr, d.SignJWT("uuid-bot", "bot", "bot", "agent"))
	expect(200, "bot", agent, "GET", "/user", nil)
	expect(400, "kazw", kaz, "PUT", "/policy/groups/super_admin/members/bot", nil)

	// The rules give kazw nothing, so this is all super admin: REST, Git HTTP
	// and the pre-receive hook.
	expect(200, "kazw", kaz, "GET", "/repos/app", nil)
	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	if !pushHTTP(t, d, dir, "kazw", "app", "main") {
		t.Error("super admin push denied")
	}
	push := func(token string) bool {
		return tryGit(t, dir, nil, "-c", "http.extraHeader=Authorization: Bearer "+token,
			"push", fmt.Sprintf("http://%s/app.git", d.HTTPAddr), "HEAD:refs/heads/other")
	}
	if push(d.SignJWT("uuid-kazw", "kazw", "kazw", "agent")) {
		t.Error("agent pushed with the super admin's subject")
	}

	// API keys and SSH keys of a super admin carry no super admin rights.
	for _, scopes := range [][]string{nil, {"repo:read"}, {"*"}} {
		resp := kaz.DoRequest(t, "POST", "/api/v1/user/tokens", map[string]any{"name": "k", "scopes": scopes})
		var key struct {
			Token string `json:"token"`
		}
		err := json.NewDecoder(resp.Body).Decode(&key)
		resp.Body.Close()
		if err != nil || key.Token == "" {
			t.Fatalf("create token: %v", err)
		}
		c := harness.NewAPIClient(d.HTTPAddr, key.Token)
		who := fmt.Sprintf("key with scopes %v", scopes)
		expect(403, who, c, "GET", "/repos/app", nil)
		expect(403, who, c, "GET", "/policy", nil)
		expect(403, who, c, "PUT", "/policy", doc("uuid-kazw", "bob"))
		if push(key.Token) {
			t.Errorf("%s pushed", who)
		}
	}
	pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	kaz.AddKey(t, strings.TrimSpace(string(pub)))
	sshEnv := []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}
	if tryGit(t, dir, sshEnv, "ls-remote", fmt.Sprintf("ssh://127.0.0.1:%s/app", sshPort(d.SSHAddr))) {
		t.Error("ssh key used super admin rights")
	}

	// Callers can see their own status.
	type user struct {
		SuperAdmin bool   `json:"super_admin"`
		Note       string `json:"super_admin_note"`
	}
	var self, fake, plain user
	getJSON(t, kaz, "/api/v1/user", &self)
	getJSON(t, impostor, "/api/v1/user", &fake)
	getJSON(t, infra, "/api/v1/user", &plain)
	if !self.SuperAdmin || fake.SuperAdmin || fake.Note == "" || plain.SuperAdmin || plain.Note != "" {
		t.Errorf("status: kazw %+v, impostor %+v, infra %+v", self, fake, plain)
	}

	// Changes and refusals are audited.
	var audit []struct {
		ActorName  string `json:"actor_name"`
		Action     string `json:"action"`
		Result     string `json:"result"`
		AuthMethod string `json:"auth_method"`
	}
	getJSON(t, kaz, "/api/v1/policy/audit", &audit)
	count := map[string]int{}
	for _, a := range audit {
		count[a.ActorName+" "+a.AuthMethod+" "+a.Result]++
	}
	// kazw's refusals: the impostor once, listing the bot once.
	for key, want := range map[string]int{
		"kazw oidc applied": 2, "kazw oidc refused": 2, "infra oidc refused": 8, "kazw apikey refused": 3, "infra oidc applied": 0,
	} {
		if count[key] != want {
			t.Errorf("audit %q = %d, want %d: %+v", key, count[key], want, audit)
		}
	}
}

func TestLastSuperAdminAndOfflineImport(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "permissions.hujson")
	const before = `{"groups":{"super_admin":["uuid-kazw"]},"combine":[{"repo":"*","principals":["kazw","infra"],"capabilities":["policy:admin"]}]}`
	if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_POLICY_FILE=" + file})
	kaz := d.APIClient(t, "kazw")
	put := func(want int, c *harness.APIClient, doc string) {
		t.Helper()
		if got := status(t, c, "PUT", "/api/v1/policy", json.RawMessage(doc)); got != want {
			t.Errorf("PUT /policy = %d, want %d: %s", got, want, doc)
		}
	}
	// An unchanged super admin group may be imported by any policy:admin.
	put(200, d.APIClient(t, "infra"), before)
	put(400, kaz, strings.Replace(before, `["uuid-kazw"]}`, `[]}`, 1))
	put(200, kaz, strings.Replace(before, `["uuid-kazw"]}`, `["uuid-kazw","ann"]}`, 1))
	put(200, kaz, before)

	// Host access is not a super admin sign-in, so offline import cannot change
	// super admins either.
	offline := func(doc string) (string, error) {
		cmd := exec.Command(combineBin, "admin", "policy", "import", "-")
		cmd.Env = append(scrubbedEnviron(), d.DataEnv()...)
		cmd.Stdin = strings.NewReader(doc)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := offline(before); err != nil {
		t.Errorf("offline import keeping super admins: %v\n%s", err, out)
	}
	if out, err := offline(strings.Replace(before, `["uuid-kazw"]}`, `["uuid-infra"]}`, 1)); err == nil || !strings.Contains(out, "requires super admin") {
		t.Errorf("offline import replaced super admins: %v\n%s", err, out)
	}
	var audit []map[string]any
	getJSON(t, kaz, "/api/v1/policy/audit", &audit)
	refused := 0
	for _, a := range audit {
		if a["actor_name"] == "offline-admin" && a["result"] == "refused" {
			refused++
		}
	}
	if refused != 1 {
		t.Errorf("offline refusals audited = %d, want 1: %v", refused, audit)
	}
}
