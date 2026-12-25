package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

type teamStatus struct {
	State        string   `json:"state"`
	GrantsActive bool     `json:"grants_active"`
	ETag         string   `json:"etag"`
	LastSuccess  *string  `json:"last_success"`
	LastError    string   `json:"last_error"`
	Warnings     []string `json:"warnings"`
	Teams        []struct {
		Slug    string `json:"slug"`
		Members int    `json:"members"`
	} `json:"teams"`
}

// Team grants follow Hive on every transport, with no daemon restart.
func TestTeamGrants(t *testing.T) {
	t.Parallel()
	ca := harness.NewCA(t)
	hive := harness.StartFakeHive(t, ca)
	hive.Break("not ready")
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_HIVE_URL=" + hive.URL, "COMBINE_HIVE_CERT=" + combineCert,
		"COMBINE_HIVE_KEY=" + combineKey, "COMBINE_HIVE_CA_CERT=" + ca.File,
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	cli := func(args ...string) (string, error) {
		cmd := exec.Command(combineBin, args...)
		cmd.Env = append(append(scrubbedEnviron(), d.DataEnv()...), "COMBINE_HIVE_URL="+hive.URL)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := cli("admin", "team-sync", "--interval", "5s"); err != nil || !strings.Contains(out, "interval=5s stale_after=24h0m0s") {
		t.Fatalf("team-sync: %v\n%s", err, out)
	}
	if out, err := cli("admin", "team-sync", "--stale-after", "1s"); err == nil {
		t.Errorf("accepted a one second stale limit: %s", out)
	}

	root := d.APIClient(t, "root")
	var st teamStatus
	// waitFor polls the status API until ok, for at most one default interval
	// and a bit.
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			st = teamStatus{}
			getJSON(t, root, "/api/v1/policy/teams", &st)
			if ok() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s: %+v", what, st)
	}
	synced := func() { // until the latest change of the fake Hive is stored
		t.Helper()
		// The stored ETag, not Hive having answered, shows that Combine uses it.
		want := hive.ETag()
		waitFor("sync", func() bool { return st.ETag == want && st.LastError == "" })
	}

	root.CreateRepo(t, "app", false)
	expect := func(want int, who string, c *harness.APIClient, method, path string, body any) {
		t.Helper()
		if got := status(t, c, method, "/api/v1"+path, body); got != want {
			t.Errorf("%s: %s %s = %d, want %d", who, method, path, got, want)
		}
	}
	rules := func(principals ...string) json.RawMessage {
		out, err := json.Marshal(map[string]any{"combine": []any{
			map[string]any{"repo": "app", "principals": principals, "capabilities": []string{"repo:read", "repo:write"}},
			map[string]any{"repo": "*", "principals": []string{"uuid-alice", "alice", "bot"}, "capabilities": []string{"key:manage"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	waitFor("the first failure", func() bool { return st.LastError != "" })
	if st.State != "never_synced" || st.GrantsActive || st.LastSuccess != nil {
		t.Errorf("status before the first sync = %+v", st)
	}
	expect(400, "never synced", root, "PUT", "/policy", rules("team:eng"))

	alice := harness.Member{Kind: "user", Principal: "uuid-alice", Username: "alice"}
	bot := harness.Member{Kind: "agent", Principal: "bot", Username: "bot"}
	hive.Set("eng", []harness.Member{alice, bot})
	hive.Set("ops", []harness.Member{bot})
	hive.Break("")
	synced()
	if st.State != "active" || !st.GrantsActive || len(st.Teams) != 2 || st.ETag != "epoch-2-hash" {
		t.Errorf("status = %+v", st)
	}
	var hr struct {
		Checks []struct{ Name, Severity string } `json:"checks"`
	}
	getJSON(t, root, "/v1/health", &hr)
	if !slices.Contains(hr.Checks, struct{ Name, Severity string }{"hive-sync", "ok"}) {
		t.Errorf("GET /v1/health: checks = %+v, want hive-sync ok", hr.Checks)
	}
	expect(400, "unknown team", root, "PUT", "/policy", rules("team:nope"))
	expect(400, "team as super admin", root, "PUT", "/policy", map[string]any{"groups": map[string]any{"super_admin": []string{"team:eng"}}})
	expect(400, "team in a group", root, "PUT", "/policy", map[string]any{"groups": map[string]any{"x": []string{"team:eng"}}})
	expect(200, "known team", root, "PUT", "/policy", rules("team:eng"))

	agent := func(name string) (*harness.APIClient, []string) {
		cert, key := ca.Issue(t, name)
		return harness.NewMTLSClient(mtlsAddr, ca.TLSConfig(t, cert, key)),
			[]string{"GIT_SSL_CERT=" + cert, "GIT_SSL_KEY=" + key, "GIT_SSL_CAINFO=" + ca.File}
	}
	aliceAPI := d.APIClient(t, "alice")
	botAPI, botGit := agent("bot")
	// Forged group claims are covered by the policy and hook tests, because the
	// stub issuer cannot set groups.
	byName, byNameGit := agent("alice")
	otherBot, _ := agent("uuid-bot")

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	n := 0
	pushMTLS := func(env []string) bool {
		n++
		return tryGit(t, dir, env, "push", fmt.Sprintf("https://%s/app.git", mtlsAddr), fmt.Sprintf("HEAD:refs/heads/m%d", n))
	}

	expect(200, "alice", aliceAPI, "GET", "/repos/app", nil)
	expect(200, "bot", botAPI, "GET", "/repos/app", nil)
	expect(403, "outsider", d.APIClient(t, "eve"), "GET", "/repos/app", nil)
	expect(403, "agent in no team", otherBot, "GET", "/repos/app", nil)
	// Shows that the certificate itself works when a later push is denied.
	if !pushMTLS(botGit) || !pushHTTP(t, d, dir, "alice", "app", "main") {
		t.Error("team member push denied")
	}

	// An agent takes its name back from a person, who must then choose another
	// and keeps their team.
	expect(403, "agent named like a username", byName, "GET", "/repos/app", nil)
	expect(403, "person with an agent's name", aliceAPI, "GET", "/repos/app", nil)
	aliceAPI = harness.NewAPIClient(d.HTTPAddr, d.SignJWT("uuid-alice", "alicia", "Alice", "user"))
	expect(200, "alice renamed", aliceAPI, "GET", "/repos/app", nil)
	if pushMTLS(byNameGit) {
		t.Error("agent pushed with a person's username")
	}

	// Credentials act for whoever created them, also when an agent has the name
	// that a person had before.
	token := func(c *harness.APIClient) string {
		t.Helper()
		resp := c.DoRequest(t, "POST", "/api/v1/user/tokens", map[string]any{"name": "k"})
		defer resp.Body.Close()
		var out struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.Token == "" {
			t.Fatalf("create token: %v", err)
		}
		return out.Token
	}
	aliceKey, agentKey := token(aliceAPI), token(byName)
	expect(200, "alice's API key", harness.NewAPIClient(d.HTTPAddr, aliceKey), "GET", "/repos/app", nil)
	expect(403, "API key of the agent named alice", harness.NewAPIClient(d.HTTPAddr, agentKey), "GET", "/repos/app", nil)
	sshAs := func(c *harness.APIClient) func() bool {
		pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pub, err := os.ReadFile(pubPath)
		if err != nil {
			t.Fatal(err)
		}
		c.AddKey(t, strings.TrimSpace(string(pub)))
		env := []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}
		return func() bool {
			n++
			return tryGit(t, dir, env, "push", fmt.Sprintf("ssh://127.0.0.1:%s/app", sshPort(d.SSHAddr)), fmt.Sprintf("HEAD:refs/heads/s%d", n))
		}
	}
	botSSH, aliceSSH, agentSSH := sshAs(botAPI), sshAs(aliceAPI), sshAs(byName)
	if !botSSH() || !aliceSSH() {
		t.Error("team member ssh push denied")
	}
	if agentSSH() {
		t.Error("ssh key of the agent named alice got alice's team")
	}
	bridge := startMCPBridge(t, "http://"+d.HTTPAddr, aliceKey)
	bridge.call(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	if got := bridge.callTool(t, "get_repo", map[string]any{"repo": "app"}); !strings.Contains(got, "app") {
		t.Errorf("mcp get_repo = %s", got)
	}
	var me struct {
		Teams []string `json:"teams"`
	}
	getJSON(t, botAPI, "/api/v1/user", &me)
	slices.Sort(me.Teams)
	if !slices.Equal(me.Teams, []string{"eng", "ops"}) {
		t.Errorf("bot's teams = %q", me.Teams)
	}

	// A malformed answer changes nothing: no teams list is not "no teams".
	hive.Break(`{"etag":"x"}`)
	waitFor("the failure", func() bool { return st.LastError != "" })
	expect(200, "bot during an outage", botAPI, "GET", "/repos/app", nil)
	hive.Break("")
	_, before := hive.Counts()
	waitFor("a 304", func() bool { _, n := hive.Counts(); return n > before && st.LastError == "" })

	// Leaving the team ends access everywhere.
	hive.Set("eng", []harness.Member{alice})
	synced()
	expect(403, "removed bot", botAPI, "GET", "/repos/app", nil)
	if pushMTLS(botGit) || botSSH() {
		t.Error("removed member pushed")
	}
	expect(200, "alice", aliceAPI, "GET", "/repos/app", nil)

	// A deleted team grants nothing, warns (also about its unlimited repo:write), and does not block other edits.
	hive.Set("eng", nil)
	synced()
	expect(403, "alice after deletion", aliceAPI, "GET", "/repos/app", nil)
	resp := root.DoRequest(t, "PUT", "/api/v1/policy", rules("team:eng", "eve"))
	var saved struct {
		Warnings []string `json:"warnings"`
	}
	err := json.NewDecoder(resp.Body).Decode(&saved)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || len(saved.Warnings) != 2 || !strings.Contains(saved.Warnings[0], `"eng" does not exist`) || !strings.Contains(saved.Warnings[1], `"eng" strong rights: repo:write`) {
		t.Errorf("unrelated edit = %d, %+v, %v", resp.StatusCode, saved, err)
	}
	expect(200, "eve", d.APIClient(t, "eve"), "GET", "/repos/app", nil)
	expect(200, "dropping the team", root, "PUT", "/policy", rules("eve"))
	expect(400, "adding it again", root, "PUT", "/policy", rules("eve", "team:eng"))

	// The offline import applies the same checks.
	file := t.TempDir() + "/policy.json"
	for team, ok := range map[string]bool{"team:ops": true, "team:nope": false} {
		doc := strings.Replace(string(rules(team)), `"combine":[`, `"combine":[{"repo":"*","principals":["root"],"capabilities":["*"]},`, 1)
		if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := cli("admin", "policy", "import", file); (err == nil) != ok {
			t.Errorf("offline import of %s: %v\n%s", team, err, out)
		}
	}
}

// Without a Hive URL the feature is off.
func TestTeamsWithoutHive(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_BOOTSTRAP_ADMINS=root"})
	root := d.APIClient(t, "root")
	var st teamStatus
	getJSON(t, root, "/api/v1/policy/teams", &st)
	if st.State != "not_configured" || st.GrantsActive {
		t.Errorf("status = %+v", st)
	}
	resp := root.DoRequest(t, "PUT", "/api/v1/policy", map[string]any{"combine": []any{
		map[string]any{"repo": "*", "principals": []string{"team:eng"}, "capabilities": []string{"repo:read"}},
	}})
	var out struct {
		Error string `json:"error"`
	}
	err := json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusBadRequest || !strings.Contains(out.Error, "Hive is not configured") {
		t.Errorf("adding a team = %d %q, %v", resp.StatusCode, out.Error, err)
	}
}
