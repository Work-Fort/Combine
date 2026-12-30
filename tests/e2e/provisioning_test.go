package e2e

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// importSource is a public repository on another server.
type importSource struct {
	url, ca string
	// asked is closed once the content is wanted, which is sent after release.
	asked, release chan struct{}
	credentials    atomic.Int32
}

func startImportSource(t *testing.T) *importSource {
	t.Helper()
	s := &importSource{asked: make(chan struct{}), release: make(chan struct{})}
	dir := t.TempDir()
	bare, work := filepath.Join(dir, "source.git"), filepath.Join(dir, "work")
	for _, args := range [][]string{
		{"init", "-q", "--bare", "-b", "main", bare}, {"init", "-q", "-b", "main", work},
		{"-C", work, "commit", "-q", "--allow-empty", "-m", "first"}, {"-C", work, "push", "-q", bare, "main"},
	} {
		if out, err := runGitE2E(t, dir, nil, args...); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	serve := gitUpstreamHandler(bare, "", func(string) {})
	var first sync.Once
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			s.credentials.Add(1)
		}
		if r.Method == http.MethodPost {
			first.Do(func() { close(s.asked) })
			select {
			case <-s.release:
			case <-r.Context().Done():
				return
			}
		}
		serve.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.url, s.ca = srv.URL+"/upstream.git", filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(s.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// Flow creates repositories for a person of a Hive team, who then makes the first
// push over HTTP with their OIDC token, never with an SSH key. A cleanup never removes a repository that was pushed to.
func TestProvisioning(t *testing.T) {
	t.Parallel()
	ca := harness.NewCA(t)
	hive := harness.StartFakeHive(t, ca)
	alice := harness.Member{Kind: "user", Principal: "uuid-alice", Username: "alice"}
	bob := harness.Member{Kind: "user", Principal: "uuid-bob", Username: "bob"}
	bot := harness.Member{Kind: "agent", Principal: "bot", Username: "bot"}
	lead := harness.Member{Kind: "agent", Principal: "lead", Username: "lead"}
	hive.Set("eng", []harness.Member{alice, bob, bot, lead})
	hive.SetProjects("eng", "prj_1")
	// Both lead the project, but only the policy lets "lead" write to main branches.
	hive.SetLeads("prj_1", "bot", "lead")
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	source := startImportSource(t)
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=root",
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=127.0.0.1", "COMBINE_UPSTREAM_ALLOW_PRIVATE=true", "COMBINE_UPSTREAM_CA_CERT=" + source.ca,
		"COMBINE_HIVE_URL=" + hive.URL, "COMBINE_HIVE_CERT=" + combineCert,
		"COMBINE_HIVE_KEY=" + combineKey, "COMBINE_HIVE_CA_CERT=" + ca.File,
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	root := d.APIClient(t, "root")
	grants := ""
	for _, op := range []string{"repo-preview", "repo-create", "webhook-create", "repo-conditional-delete", "webhook-conditional-delete", "import-start", "import-status"} {
		grants += fmt.Sprintf(`{"permission": "combine:delegate:%s", "scope": {"team": "tm_eng"}},`, op)
	}
	if got := status(t, root, "PUT", "/api/v1/policy", json.RawMessage(`{"combine": [
		{"repo": "*", "principals": ["uuid-alice", "uuid-bob", "bot", "lead"], "capabilities": ["key:manage"]},
		{"repo": "*", "principals": ["lead"], "capabilities": ["repo:read", "repo:write"]},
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
	leadAPI, _ := agent("lead")

	// The daemon serves the opt-in to setup grants to its policy administrator only. This
	// Hive doesn't tell in which order it created its teams, so nothing can be enabled.
	optIn := json.RawMessage(`{"idempotency_key": "on", "service_principal": "flow", "operations": ["combine:delegate:repo-create"], "base_revision": "0"}`)
	if got := status(t, root, "GET", "/api/v1/policy/setup-grants/rules", nil); got != 200 {
		t.Errorf("list setup grant rules = %d", got)
	}
	if got := status(t, flow, "GET", "/api/v1/policy/setup-grants/rules", nil); got != 403 {
		t.Errorf("list setup grant rules as a service = %d", got)
	}
	if got := status(t, root, "POST", "/api/v1/policy/setup-grants/rules/enable", optIn); got != 503 {
		t.Errorf("enable setup grants without a team history = %d", got)
	}

	aliceToken := d.SignJWT("uuid-alice", "alice", "Alice", "user")
	claims, err := base64.RawURLEncoding.DecodeString(strings.Split(aliceToken, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var token struct{ Iss string }
	if err := json.Unmarshal(claims, &token); err != nil {
		t.Fatal(err)
	}
	// Without a key for them, the server takes no token of a person, and says so.
	off := harness.NewAPIClient(d.HTTPAddr, aliceToken).DoRequest(t, "POST", "/api/v1/import-sources",
		map[string]any{"source_url": "https://github.com/acme/private", "token": "made-up", "team_id": "tm_eng"})
	answer, _ := io.ReadAll(off.Body)
	_ = off.Body.Close()
	if off.StatusCode != 503 || !strings.Contains(string(answer), "no key file") {
		t.Errorf("import source without a key = %d %s", off.StatusCode, answer)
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
	createWith := func(name, key, mergePolicy string) (id string) {
		t.Helper()
		private := map[string]any{"name": name, "private": true}
		_, preview := call("/preview", map[string]any{"name": name, "project_id": "prj_1", "requested_audience": "AUDIENCE_SCOPE_TEAM", "merge_policy": mergePolicy})
		audience, _ := preview["audience"].(map[string]any)
		request := map[string]any{
			"idempotency_key": key, "repo": private, "project_id": "prj_1", "merge_policy": mergePolicy,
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
	create := func(name, key string) string {
		t.Helper()
		return createWith(name, key, "MERGE_POLICY_LEAD_APPROVES")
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
	person, key := transports["http"].alice, transports["ssh"].alice
	for name, mergePolicy := range map[string]string{"lead": "MERGE_POLICY_LEAD_APPROVES", "human": "MERGE_POLICY_HUMAN_ONLY"} {
		repo := "first-" + name
		id := createWith(repo, "k-"+name, mergePolicy)
		// None of these uses up the first push.
		for transport, x := range transports {
			trunk := "HEAD:refs/heads/trunk"
			var wg sync.WaitGroup
			for what, p := range map[string]struct {
				by   client
				refs []string
			}{
				"another person":  {x.bob, []string{trunk}},
				"a Lead":          {x.bot, []string{trunk}},
				"a tag":           {x.alice, []string{"HEAD:refs/tags/v1"}},
				"a branch, a tag": {x.alice, []string{trunk, "HEAD:refs/tags/v1"}},
				"two branches":    {x.alice, []string{trunk, "HEAD:refs/heads/x"}},
				"another ref":     {x.alice, []string{"HEAD:refs/notes/x"}},
				"a delete":        {x.alice, []string{":refs/heads/trunk"}},
			} {
				wg.Go(func() {
					if push(p.by, repo, p.refs...) {
						t.Errorf("%s: %s was pushed first over %s", name, what, transport)
					}
				})
			}
			wg.Wait()
		}
		if push(key, repo, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: the creator's SSH key made the first push", name)
		}
		if !push(person, repo, "HEAD:refs/heads/trunk") {
			t.Fatalf("%s: the creator's first push was refused", name)
		}
		if got := head(repo); got != "refs/heads/trunk" {
			t.Errorf("%s: default branch = %s", name, got)
		}
		if got := remove(id, "k-"+name); got != 409 {
			t.Errorf("%s: a pushed repository was removed: %d", name, got)
		}
		// The same push again, as after a lost answer.
		if !push(person, repo, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: repeating the push failed", name)
		}
		harness.GitAddCommit(t, dir, name+".txt", "b\n", "second "+name)
		for transport, x := range transports {
			if push(x.alice, repo, "HEAD:refs/heads/trunk") || push(x.alice, repo, "--force", "HEAD:refs/heads/trunk") || push(x.alice, repo, ":refs/heads/trunk") {
				t.Errorf("%s: the creator got more than the first push over %s", name, transport)
			}
			if !push(x.alice, repo, "HEAD:refs/heads/feat/"+transport) {
				t.Errorf("%s: a member can't push a branch over %s", name, transport)
			}
		}
		// Even emptied, it doesn't start again.
		for _, ref := range []string{"refs/heads/trunk", "refs/heads/feat/http", "refs/heads/feat/ssh"} {
			if out, err := exec.CommandContext(t.Context(), "git", "--git-dir", filepath.Join(d.DataDir, "repos", repo+".git"), "update-ref", "-d", ref).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		if push(person, repo, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: a second first push", name)
		}
		if got := remove(id, "k-"+name); got != 409 {
			t.Errorf("%s: an emptied repository was removed: %d", name, got)
		}

		// Removed and made again, it is a new repository with a right of its own.
		again := "again-" + name
		if got := remove(createWith(again, "k-again-"+name, mergePolicy), "k-again-"+name); got != 200 {
			t.Fatalf("%s: remove = %d", name, got)
		}
		if push(person, again, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: a push into a removed repository", name)
		}
		createWith(again, "k-again2-"+name, mergePolicy)
		if !push(person, again, "HEAD:refs/heads/trunk") {
			t.Errorf("%s: the first push into the remade repository was refused", name)
		}
	}

	t.Run("two first pushes at once", func(t *testing.T) {
		for i := range 3 {
			repo := fmt.Sprint("both-", i)
			create(repo, "k-"+repo)
			var ok [2]bool
			var wg sync.WaitGroup
			wg.Go(func() { ok[0] = push(person, repo, "HEAD:refs/heads/one") })
			wg.Go(func() { ok[1] = push(person, repo, "HEAD:refs/heads/two") })
			wg.Wait()
			if want := map[bool]string{true: "refs/heads/one", false: "refs/heads/two"}[ok[0]]; ok[0] == ok[1] || head(repo) != want {
				t.Errorf("pushes = %v, default branch %s", ok, head(repo))
			}
		}
	})
	t.Run("a push racing the delete", func(t *testing.T) {
		kept := 0
		// Over SSH a Lead pushes, whom the policy and the merge policy allow it.
		pushers := []client{person, ssh(leadAPI)}
		var alone [2]time.Duration
		for i, c := range pushers {
			repo := fmt.Sprint("alone-", i)
			id := create(repo, "k-"+repo)
			start := time.Now()
			pushed := push(c, repo, "HEAD:refs/heads/trunk")
			alone[i] = time.Since(start)
			if !pushed || remove(id, "k-"+repo) != 409 {
				t.Errorf("%s: without a race, the push was refused or the repository removed", repo)
			}
		}
		for i := range 6 {
			repo := fmt.Sprint("race-", i)
			id := create(repo, "k-"+repo)
			var pushed bool
			var code int
			var wg sync.WaitGroup
			wg.Go(func() { pushed = push(pushers[i%2], repo, "HEAD:refs/heads/trunk") })
			wg.Go(func() {
				// At the start of the push, in the middle, and near its end.
				time.Sleep(alone[i%2] * time.Duration(i/2) / 2)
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
	t.Run("an import goes on after a restart", func(t *testing.T) {
		_, preview := call("/preview", map[string]any{
			"name": "imported", "project_id": "prj_1", "requested_audience": "AUDIENCE_SCOPE_TEAM", "merge_policy": "MERGE_POLICY_LEAD_APPROVES", "public_url": source.url,
		})
		audience, _ := preview["audience"].(map[string]any)
		if info, _ := preview["source"].(map[string]any); info["default_branch"] != "main" || preview["blocked_reasons"] != nil {
			t.Errorf("preview = %v", preview)
		}
		code, got := call("/imports", map[string]any{
			"idempotency_key": "k-imported", "public_url": source.url, "name": "imported", "project_id": "prj_1", "merge_policy": "MERGE_POLICY_LEAD_APPROVES",
			"requested_audience": "AUDIENCE_SCOPE_TEAM", "expected_audience_digest": audience["digest"],
		})
		op, _ := got["operation"].(map[string]any)
		if code != 202 || op["state"] != "IMPORT_STATE_RUNNING" {
			t.Fatalf("start = %d %v", code, got)
		}
		select {
		case <-source.asked:
		case <-time.After(20 * time.Second):
			t.Fatal("nothing was fetched")
		}
		d.Restart(t)
		close(source.release)
		id := fmt.Sprint(op["operation_id"])
		for end := time.Now().Add(60 * time.Second); op["state"] != "IMPORT_STATE_PUBLISHED"; time.Sleep(200 * time.Millisecond) {
			if code, got = call("/imports/"+id+"/status", map[string]any{"operation_id": id}); time.Now().After(end) || code != 200 {
				t.Fatalf("status = %d %v", code, got)
			}
			op, _ = got["operation"].(map[string]any)
		}
		if out, err := runGitE2E(t, t.TempDir(), nil, append(slices.Clone(person.args), "clone", person.url+"imported.git", "x")...); err != nil {
			t.Errorf("clone: %v %s", err, out)
		}
		// Nobody has the right to a first push into what was imported.
		if push(person, "imported", "HEAD:refs/heads/main") {
			t.Error("pushed to the main branch")
		}
		if auth := source.credentials.Load(); auth != 0 {
			t.Errorf("%d requests to the source had a credential", auth)
		}
	})
	t.Run("the person left the team", func(t *testing.T) {
		create("left", "k-left")
		hive.Set("eng", []harness.Member{bob, bot, lead})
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
