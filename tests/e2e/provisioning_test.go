package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// Flow creates repositories for a person of a Hive team, who then makes the first
// push over HTTP or SSH. A cleanup never removes a repository that was pushed to.
func TestProvisioning(t *testing.T) {
	t.Parallel()
	ca := harness.NewCA(t)
	hive := harness.StartFakeHive(t, ca)
	alice := harness.Member{Kind: "user", Principal: "uuid-alice", Username: "alice"}
	bob := harness.Member{Kind: "user", Principal: "uuid-bob", Username: "bob"}
	bot := harness.Member{Kind: "agent", Principal: "bot", Username: "bot"}
	hive.Set("eng", []harness.Member{alice, bob, bot})
	hive.SetProjects("eng", "prj_1")
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_HIVE_URL=" + hive.URL, "COMBINE_HIVE_CERT=" + combineCert,
		"COMBINE_HIVE_KEY=" + combineKey, "COMBINE_HIVE_CA_CERT=" + ca.File,
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	root := d.APIClient(t, "root")
	grants := ""
	for _, op := range []string{"repo-preview", "repo-create", "webhook-create", "repo-conditional-delete", "webhook-conditional-delete"} {
		grants += fmt.Sprintf(`{"permission": "combine:delegate:%s", "scope": {"team": "tm_eng"}},`, op)
	}
	if got := status(t, root, "PUT", "/api/v1/policy", json.RawMessage(`{"combine": [
		{"repo": "*", "principals": ["uuid-alice", "uuid-bob", "bot"], "capabilities": ["key:manage"]},
		{"principals": ["*"], "grants": [
			{"permission": "combine:repo:read", "scope": {"repo": "self"}},
			{"permission": "combine:repo:write", "scope": {"repo": "self", "branch": "!~DEFAULT_BRANCH"}},
			{"permission": "combine:repo:create", "scope": {"repo": "self"}}]},
		{"principals": ["flow"], "grants": [`+strings.TrimSuffix(grants, ",")+`]}]}`)); got != 200 {
		t.Fatalf("save the policy = %d", got)
	}
	agent := func(name string) (*harness.APIClient, []string) {
		cert, key := ca.Issue(t, name)
		return harness.NewMTLSClient(mtlsAddr, ca.TLSConfig(t, cert, key)),
			[]string{"GIT_SSL_CERT=" + cert, "GIT_SSL_KEY=" + key, "GIT_SSL_CAINFO=" + ca.File}
	}
	flow, _ := agent("flow")
	botAPI, botTLS := agent("bot")

	aliceToken := d.SignJWT("uuid-alice", "alice", "Alice", "user")
	claims, err := base64.RawURLEncoding.DecodeString(strings.Split(aliceToken, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var token struct{ Iss string }
	if err := json.Unmarshal(claims, &token); err != nil {
		t.Fatal(err)
	}
	call := func(path string, body map[string]any) (int, map[string]any) {
		t.Helper()
		ctx := map[string]any{"actor_issuer": token.Iss, "actor_subject": "uuid-alice", "team_id": "tm_eng"}
		if !strings.HasSuffix(path, "/preview") {
			ctx["plan_id"], ctx["run_id"], ctx["step_id"] = "plan-1", "run-1", "repo"
		}
		body["context"] = ctx
		resp := flow.DoRequest(t, "POST", "/api/v1/provisioning"+path, body)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		out := map[string]any{}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Errorf("%s = %d %s", path, resp.StatusCode, raw)
		}
		return resp.StatusCode, out
	}
	create := func(name, key string) (id string) {
		t.Helper()
		private := map[string]any{"name": name, "private": true}
		_, preview := call("/preview", map[string]any{"name": name, "project_id": "prj_1", "requested_audience": "AUDIENCE_SCOPE_TEAM", "merge_policy": "MERGE_POLICY_LEAD_APPROVES"})
		audience, _ := preview["audience"].(map[string]any)
		request := map[string]any{
			"idempotency_key": key, "repo": private, "project_id": "prj_1", "merge_policy": "MERGE_POLICY_LEAD_APPROVES",
			"requested_audience": "AUDIENCE_SCOPE_TEAM", "expected_audience_digest": audience["digest"],
		}
		for range 2 {
			code, got := call("/repos", request)
			repo, _ := got["repo"].(map[string]any)
			next := fmt.Sprint(repo["id"])
			if code != 201 || id != "" && next != id {
				t.Fatalf("create %s = %d %v, preview %v", name, code, got, preview)
			}
			id = next
		}
		return id
	}
	remove := func(id, key string) int {
		t.Helper()
		code, got := call("/repos/"+id+"/conditional-delete", map[string]any{
			"idempotency_key": "clean-" + id, "repo_id": id, "expected_idempotency_key": key, "expected_revision": "1",
		})
		if code != 200 && got["code"] != "PROVISIONING_ERROR_CODE_RESOURCE_IN_USE" {
			t.Errorf("remove %s = %d %v", id, code, got)
		}
		return code
	}

	type client struct {
		env  []string
		args []string
		url  string
	}
	https := func(token string) client {
		return client{args: []string{"-c", "http.extraHeader=Authorization: Bearer " + token}, url: "http://" + d.HTTPAddr + "/"}
	}
	ssh := func(c *harness.APIClient) client {
		pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pub, err := os.ReadFile(pubPath)
		if err != nil {
			t.Fatal(err)
		}
		c.AddKey(t, strings.TrimSpace(string(pub)))
		return client{
			env: []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"},
			url: "ssh://127.0.0.1:" + sshPort(d.SSHAddr) + "/",
		}
	}
	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	push := func(c client, repo string, refs ...string) bool {
		t.Helper()
		return tryGit(t, dir, c.env, append(append(c.args[:len(c.args):len(c.args)], "push", c.url+repo+".git"), refs...)...)
	}
	head := func(repo string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", "--git-dir", filepath.Join(d.DataDir, "repos", repo+".git"), "symbolic-ref", "HEAD").Output()
		if err != nil {
			t.Error(err)
		}
		return strings.TrimSpace(string(out))
	}

	aliceAPI, bobAPI := d.APIClient(t, "alice"), d.APIClient(t, "bob")
	transports := map[string]struct{ alice, bob, bot client }{
		"http": {https(aliceToken), https(d.SignJWT("uuid-bob", "bob", "Bob", "user")), client{env: botTLS, url: "https://" + mtlsAddr + "/"}},
		"ssh":  {ssh(aliceAPI), ssh(bobAPI), ssh(botAPI)},
	}
	for name, x := range transports {
		repo := "first-" + name
		id := create(repo, "k-"+name)
		for what, ok := range map[string]bool{
			"another person":  push(x.bob, repo, "HEAD:refs/heads/trunk"),
			"an agent":        push(x.bot, repo, "HEAD:refs/heads/trunk"),
			"a tag":           push(x.alice, repo, "HEAD:refs/tags/v1"),
			"a branch, a tag": push(x.alice, repo, "HEAD:refs/heads/trunk", "HEAD:refs/tags/v1"),
			"two branches":    push(x.alice, repo, "HEAD:refs/heads/trunk", "HEAD:refs/heads/x"),
			"another ref":     push(x.alice, repo, "HEAD:refs/notes/x"),
			"a delete":        push(x.alice, repo, ":refs/heads/trunk"),
		} {
			if ok {
				t.Errorf("%s: %s was pushed first", name, what)
			}
		}
		if !push(x.alice, repo, "HEAD:refs/heads/trunk") {
			t.Fatalf("%s: the creator's first push was refused", name)
		}
		if got := head(repo); got != "refs/heads/trunk" {
			t.Errorf("%s: default branch = %s", name, got)
		}
		if got := remove(id, "k-"+name); got != 409 {
			t.Errorf("%s: a pushed repository was removed: %d", name, got)
		}
		// The same push again, as after a lost answer.
		if !push(x.alice, repo, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: repeating the push failed", name)
		}
		harness.GitAddCommit(t, dir, name+".txt", "b\n", "second "+name)
		if push(x.alice, repo, "HEAD:refs/heads/trunk") || push(x.alice, repo, "--force", "HEAD:refs/heads/trunk") || push(x.alice, repo, ":refs/heads/trunk") {
			t.Errorf("%s: the creator got more than the first push", name)
		}
		if !push(x.alice, repo, "HEAD:refs/heads/feat/x") {
			t.Errorf("%s: a member can't push a branch", name)
		}
		// Even emptied, it doesn't start again.
		for _, ref := range []string{"refs/heads/trunk", "refs/heads/feat/x"} {
			if out, err := exec.CommandContext(t.Context(), "git", "--git-dir", filepath.Join(d.DataDir, "repos", repo+".git"), "update-ref", "-d", ref).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		if push(x.alice, repo, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: a second first push", name)
		}
		if got := remove(id, "k-"+name); got != 409 {
			t.Errorf("%s: an emptied repository was removed: %d", name, got)
		}

		// Removed and made again, it is a new repository with a right of its own.
		again := "again-" + name
		if got := remove(create(again, "k-again-"+name), "k-again-"+name); got != 200 {
			t.Fatalf("%s: remove = %d", name, got)
		}
		if push(x.alice, again, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: a push into a removed repository", name)
		}
		create(again, "k-again2-"+name)
		if !push(x.alice, again, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: the first push into the remade repository was refused", name)
		}
	}

	t.Run("two first pushes at once", func(t *testing.T) {
		for i := range 3 {
			repo := fmt.Sprint("both-", i)
			create(repo, "k-"+repo)
			var ok [2]bool
			var wg sync.WaitGroup
			wg.Go(func() { ok[0] = push(transports["http"].alice, repo, "HEAD:refs/heads/one") })
			wg.Go(func() { ok[1] = push(transports["ssh"].alice, repo, "HEAD:refs/heads/two") })
			wg.Wait()
			if want := map[bool]string{true: "refs/heads/one", false: "refs/heads/two"}[ok[0]]; ok[0] == ok[1] || head(repo) != want {
				t.Errorf("pushes = %v, default branch %s", ok, head(repo))
			}
		}
	})
	t.Run("a push racing the delete", func(t *testing.T) {
		kept := 0
		for i := range 6 {
			name := []string{"http", "ssh"}[i%2]
			repo := fmt.Sprint("race-", i)
			id := create(repo, "k-"+repo)
			var pushed bool
			var code int
			var wg sync.WaitGroup
			wg.Go(func() { pushed = push(transports[name].alice, repo, "HEAD:refs/heads/trunk") })
			wg.Go(func() {
				time.Sleep(time.Duration(i/2) * 60 * time.Millisecond)
				code = remove(id, "k-"+repo)
			})
			wg.Wait()
			_, err := os.Stat(filepath.Join(d.DataDir, "repos", repo+".git"))
			if exists := err == nil; pushed == (code == 200) || exists != pushed {
				t.Errorf("%s: pushed %t, delete = %d, files %t", repo, pushed, code, exists)
			}
			if pushed {
				kept++
			}
		}
		t.Logf("%d of 6 pushes were first", kept)
	})
	t.Run("the person left the team", func(t *testing.T) {
		create("left", "k-left")
		hive.Set("eng", []harness.Member{bob, bot})
		// Combine asks Hive again about a project that it doesn't know.
		call("/preview", map[string]any{"name": "x", "project_id": "prj_unknown"})
		time.Sleep(1200 * time.Millisecond) // until the cached copy is read again
		for name, x := range transports {
			if push(x.alice, "left", "HEAD:refs/heads/trunk") {
				t.Errorf("%s: pushed", name)
			}
		}
	})
}
