package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Work-Fort/combine-e2e/harness"
)

// The team that owns a repository's project gets the rights of the documented
// template over the API, HTTP and SSH. No route sets the project of a repository
// yet, so the test writes it to the database, which it can only do on Postgres.
func TestProjectTeamAccess(t *testing.T) {
	t.Parallel()
	if os.Getenv("COMBINE_DB_DRIVER") != "postgres" {
		t.Skip("needs COMBINE_DB_DRIVER=postgres")
	}
	ca := harness.NewCA(t)
	hive := harness.StartFakeHive(t, ca)
	hive.Set("eng", []harness.Member{{Kind: "agent", Principal: "bot", Username: "bot"}})
	hive.Set("ops", []harness.Member{{Kind: "agent", Principal: "other", Username: "other"}})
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
	var dsn string
	for _, kv := range d.DataEnv() {
		if v, ok := strings.CutPrefix(kv, "COMBINE_DB_DATA_SOURCE="); ok {
			dsn = v
		}
	}
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	if _, err := db.Exec(t.Context(), `INSERT INTO settings (key, value, created_at, updated_at) VALUES ('hive_sync_interval', '5s', NOW(), NOW()) ON CONFLICT (key) DO UPDATE SET value = '5s'`); err != nil {
		t.Fatal(err)
	}

	root := d.APIClient(t, "root")
	synced := func() {
		t.Helper()
		want := hive.ETag()
		for deadline := time.Now().Add(45 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			var st teamStatus
			getJSON(t, root, "/api/v1/policy/teams", &st)
			if st.ETag == want {
				time.Sleep(1100 * time.Millisecond) // until the cached copy is read again
				return
			}
		}
		t.Fatal("timed out waiting for the teams")
	}
	doc, err := os.ReadFile("../../docs/policy/team-access.hujson")
	if err != nil {
		t.Fatal(err)
	}
	synced()
	save := func(source, base string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"draft": map[string]string{"hujson": source}, "base_revision": base})
		if err != nil {
			t.Fatal(err)
		}
		if got := status(t, root, "PUT", "/api/v1/policy/shared", json.RawMessage(body)); got != 200 {
			t.Fatalf("save the policy = %d", got)
		}
	}
	// The template has no right to add SSH keys.
	save(`{"combine": [{"repo": "*", "principals": ["bot", "other"], "capabilities": ["key:manage"]}]}`, "0")

	dir := t.TempDir()
	harness.GitInit(t, dir)
	harness.GitAddCommit(t, dir, "a.txt", "a\n", "initial")
	for _, name := range []string{"app", "empty"} {
		root.CreateRepo(t, name, true)
	}
	if !pushHTTP(t, d, dir, "root", "app", "main") {
		t.Fatal("root cannot push")
	}
	if _, err := db.Exec(t.Context(), `UPDATE repos SET project_id = 'prj_1'`); err != nil {
		t.Fatal(err)
	}

	type client struct {
		api        *harness.APIClient
		https, ssh []string
	}
	agent := func(name string) client {
		cert, key := ca.Issue(t, name)
		c := client{
			api:   harness.NewMTLSClient(mtlsAddr, ca.TLSConfig(t, cert, key)),
			https: []string{"GIT_SSL_CERT=" + cert, "GIT_SSL_KEY=" + key, "GIT_SSL_CAINFO=" + ca.File},
		}
		pubPath, keyPath, err := harness.GenerateSSHKey(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		pub, err := os.ReadFile(pubPath)
		if err != nil {
			t.Fatal(err)
		}
		c.api.AddKey(t, strings.TrimSpace(string(pub)))
		c.ssh = []string{"GIT_SSH_COMMAND=ssh -i " + keyPath + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"}
		return c
	}
	bot, other := agent("bot"), agent("other")
	save(string(doc), "1")
	n := 0
	check := func(when, who string, c client, member bool) {
		t.Helper()
		n++
		want := 403
		if member {
			want = 200
		}
		if got := status(t, c.api, "GET", "/api/v1/repos/app", nil); got != want {
			t.Errorf("%s: %s reads the repository = %d, want %d", when, who, got, want)
		}
		for transport, x := range map[string]struct {
			env []string
			url string
		}{
			"https": {c.https, "https://" + mtlsAddr + "/"},
			"ssh":   {c.ssh, "ssh://127.0.0.1:" + sshPort(d.SSHAddr) + "/"},
		} {
			for _, op := range []struct {
				name string
				args []string
				want bool
			}{
				{"fetch", []string{"ls-remote", x.url + "app.git"}, member},
				{"push a branch", []string{"push", x.url + "app.git", fmt.Sprintf("HEAD:refs/heads/feat/%s%d", transport, n)}, member},
				{"push the default branch", []string{"push", "--force", x.url + "app.git", "HEAD:refs/heads/main", "HEAD:refs/heads/feat/both"}, false},
				{"delete the default branch", []string{"push", x.url + "app.git", ":refs/heads/main"}, false},
				{"push a tag", []string{"push", x.url + "app.git", "HEAD:refs/tags/v1"}, false},
				{"first push", []string{"push", x.url + "empty.git", "HEAD:refs/heads/feat/x"}, false},
				{"create by push", []string{"push", x.url + "created.git", "HEAD:refs/heads/feat/x"}, false},
			} {
				if got := tryGit(t, dir, x.env, op.args...); got != op.want {
					t.Errorf("%s: %s over %s, %s: %v, want %v", when, who, transport, op.name, got, op.want)
				}
			}
		}
	}
	// Otherwise a push of the default branch would have nothing to do.
	harness.GitAddCommit(t, dir, "b.txt", "b\n", "second")

	check("at first", "bot", bot, true)
	check("at first", "other", other, false)

	// A team rule that also covers the default branch stops at the merge policy.
	save(`{"combine": [{"repo": "self", "principals": ["*"], "capabilities": ["repo:read", "repo:write"]}]}`, "2")
	push := func(when, ref string, want bool) {
		t.Helper()
		for transport, x := range map[string]struct {
			env []string
			url string
		}{
			"https": {bot.https, "https://" + mtlsAddr + "/app.git"},
			"ssh":   {bot.ssh, "ssh://127.0.0.1:" + sshPort(d.SSHAddr) + "/app.git"},
		} {
			// A commit of its own, so that there is something to push.
			harness.GitAddCommit(t, dir, transport+".txt", when+"\n", when+" "+transport)
			if got := tryGit(t, dir, x.env, "push", x.url, "HEAD:"+ref); got != want {
				t.Errorf("%s: bot pushes %s over %s: %v, want %v", when, ref, transport, got, want)
			}
		}
	}
	push("without a merge policy", "refs/heads/main", true)
	if _, err := db.Exec(t.Context(), `UPDATE repos SET merge_ceiling = 2, merge_ceiling_revision = 1 WHERE name = 'app'`); err != nil {
		t.Fatal(err)
	}
	push("human only", "refs/heads/main", false)
	push("human only, a branch", "refs/heads/feat/human", true)

	// Lead approves: Hive is asked at each push, whatever the last sync said.
	if _, err := db.Exec(t.Context(), `UPDATE repos SET merge_ceiling = 1, merge_ceiling_revision = 2 WHERE name = 'app'`); err != nil {
		t.Fatal(err)
	}
	push("not a Lead", "refs/heads/main", false)
	hive.SetLeads("prj_2", "bot")
	push("Lead of another project", "refs/heads/main", false)
	hive.SetLeads("prj_1", "bot")
	push("Lead", "refs/heads/main", true)
	hive.Break("{}")
	push("Lead, Hive broken", "refs/heads/main", false)
	push("Lead, Hive broken, a branch", "refs/heads/feat/broken", true)
	hive.Break("")
	hive.SetLeads("prj_1", "other")
	push("removed Lead", "refs/heads/main", false)
	harness.GitAddCommit(t, dir, "mixed.txt", "m\n", "mixed")
	for transport, x := range map[string][2]any{
		"https": {bot.https, "https://" + mtlsAddr + "/app.git"},
		"ssh":   {bot.ssh, "ssh://127.0.0.1:" + sshPort(d.SSHAddr) + "/app.git"},
	} {
		if tryGit(t, dir, x[0].([]string), "push", x[1].(string), "HEAD:refs/heads/feat/mixed", "HEAD:refs/heads/main") {
			t.Errorf("removed Lead pushes main with a branch over %s", transport)
		}
		if tryGit(t, dir, nil, "--git-dir="+d.DataDir+"/repos/app.git", "show-ref", "--verify", "refs/heads/feat/mixed") {
			t.Errorf("a refused push over %s left a branch", transport)
		}
	}
	save(string(doc), "3")
	hive.SetProjects("eng")
	hive.SetProjects("ops", "prj_1")
	synced()
	check("after a move", "bot", bot, false)
	check("after a move", "other", other, true)
	hive.SetProjects("ops")
	synced()
	check("after a delete", "other", other, false)
}
