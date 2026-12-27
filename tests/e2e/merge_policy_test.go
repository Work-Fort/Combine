package e2e

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// The merge policy of a repository holds for git push over HTTP and SSH, where
// the hook runs in a process of its own.
func TestMergePolicy_Push(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{"COMBINE_BOOTSTRAP_SUPER_ADMIN=uuid-owner"})
	person := d.APIClient(t, "owner")
	// The agent has every right that the owner has.
	if code := status(t, person, "PUT", "/api/v1/policy", map[string]any{"combine": []any{
		map[string]any{"repo": "*", "principals": []string{"uuid-owner", "uuid-lead"}, "capabilities": []string{"*"}},
	}}); code != http.StatusOK {
		t.Fatalf("set the access policy = %d", code)
	}
	agentToken := d.SignJWT("uuid-lead", "lead", "lead", "agent")
	http1 := func(token, repo string) []string {
		return []string{"-c", "http.extraHeader=Authorization: Bearer " + token, "push", fmt.Sprintf("http://%s/%s.git", d.HTTPAddr, repo)}
	}
	// A key of the owner: it doesn't prove who holds it.
	pub, priv, err := harness.GenerateSSHKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(pub)
	if err != nil {
		t.Fatal(err)
	}
	if code := status(t, person, "POST", "/api/v1/user/keys", map[string]any{"key": strings.TrimSpace(string(raw))}); code/100 != 2 {
		t.Fatalf("add key = %d", code)
	}
	sshEnv := []string{"GIT_SSH_COMMAND=ssh -F /dev/null -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i " + priv}

	work := t.TempDir()
	harness.GitInit(t, work)
	harness.GitAddCommit(t, work, "a.txt", "a\n", "first")
	pushSSH := func(repo string, refs ...string) bool {
		return tryGit(t, work, sshEnv, append([]string{"push", fmt.Sprintf("ssh://git@%s/%s", d.SSHAddr, repo)}, refs...)...)
	}
	personToken := d.SignJWT("uuid-owner", "owner", "owner", "user")
	pushPerson := func(repo string, refs ...string) bool {
		return tryGit(t, work, nil, append(http1(personToken, repo), refs...)...)
	}
	pushAgent := func(repo string, refs ...string) bool {
		return tryGit(t, work, nil, append(http1(agentToken, repo), refs...)...)
	}
	want := func(what string, got, ok bool) {
		t.Helper()
		if got != ok {
			t.Errorf("%s: pushed = %t, want %t", what, got, ok)
		}
	}
	set := func(repo, policy, revision string) {
		t.Helper()
		id, _ := person.GetRepo(t, repo)["id"].(string)
		path := "/api/v1/provisioning/repos/" + id + "/merge-policy"
		body := map[string]any{"merge_policy": policy, "expected_revision": revision}
		if code := status(t, harness.NewAPIClient(d.HTTPAddr, agentToken), "PUT", path, body); code != http.StatusForbidden {
			t.Errorf("an agent sets the policy = %d", code)
		}
		if code := status(t, person, "PUT", path, body); code != http.StatusOK {
			t.Fatalf("set policy = %d", code)
		}
	}

	want("owner creates app", pushSSH("app", "main"), true)
	want("owner creates empty", pushSSH("empty", "main"), true)
	want("owner empties it", tryGit(t, d.DataDir+"/repos/empty.git", nil, "update-ref", "-d", "refs/heads/main"), true)
	set("app", "MERGE_POLICY_HUMAN_ONLY", "0")
	set("empty", "MERGE_POLICY_HUMAN_ONLY", "0")

	// Without a commit, any first branch becomes the default branch.
	want("ssh key starts empty", pushSSH("empty", "main"), false)
	want("ssh key starts empty with a feature branch", pushSSH("empty", "main:refs/heads/feat/a"), false)
	want("person starts empty", pushPerson("empty", "main"), true)

	harness.GitAddCommit(t, work, "b.txt", "b\n", "second")
	want("ssh key pushes main", pushSSH("app", "main"), false)
	want("ssh key forces main", pushSSH("app", "+main"), false)
	want("ssh key deletes main", pushSSH("app", ":main"), false)
	want("ssh key pushes main with another branch", pushSSH("app", "main", "main:refs/heads/feat/x"), false)
	want("ssh key pushes a feature branch", pushSSH("app", "main:refs/heads/feat/a"), true)
	want("ssh key pushes a tag", pushSSH("app", "main:refs/tags/v1"), true)
	want("agent pushes main", pushAgent("app", "main"), false)
	want("agent pushes a feature branch", pushAgent("app", "main:refs/heads/feat/c"), true)
	want("person pushes main", pushPerson("app", "main"), true)

	set("app", "MERGE_POLICY_UPSTREAM_ONLY", "1")
	harness.GitAddCommit(t, work, "c.txt", "c\n", "third")
	want("person pushes main, upstream only", pushPerson("app", "main"), false)
	want("person pushes a feature branch, upstream only", pushPerson("app", "main:refs/heads/feat/b"), true)

	set("app", "MERGE_POLICY_LEAD_APPROVES", "2")
	want("ssh key pushes main, lead approves", pushSSH("app", "main"), false)
	want("agent pushes main, lead approves", pushAgent("app", "main"), false)
	want("ssh key pushes a feature branch, lead approves", pushSSH("app", "main:refs/heads/feat/d"), true)
	want("person pushes main, lead approves", pushPerson("app", "main"), true)
}
