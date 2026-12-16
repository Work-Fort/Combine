package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// Who can read public and private repositories over HTTP and SSH with each
// access setting locked down.
func TestAccessSettings(t *testing.T) {
	t.Parallel()
	type access struct{ public, private bool }
	var (
		none   = access{}
		public = access{public: true}
		all    = access{public: true, private: true}
	)
	for _, tc := range []struct {
		name string
		env  []string
		want map[string]access
		log  string
	}{
		{
			name: "defaults",
			want: map[string]access{
				"http anonymous": public, "http owner": all, "http other": public,
				"ssh keyless": public, "ssh unknown key": public, "ssh owner": all, "ssh other": public,
			},
			log: "setting=anon_access value=read-only source=database",
		},
		{
			name: "keyless off",
			env:  []string{"COMBINE_ALLOW_KEYLESS=false"},
			want: map[string]access{
				"http anonymous": none, "http owner": all, "http other": public,
				// A key nobody registered is still a key.
				"ssh keyless": none, "ssh unknown key": public, "ssh owner": all, "ssh other": public,
			},
			log: "COMBINE_ALLOW_KEYLESS overrides the database",
		},
		{
			name: "anonymous off",
			env:  []string{"COMBINE_ANON_ACCESS=no-access"},
			want: map[string]access{
				"http anonymous": none, "http owner": all, "http other": public,
				"ssh keyless": none, "ssh unknown key": none, "ssh owner": all, "ssh other": public,
			},
			log: "COMBINE_ANON_ACCESS overrides the database",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := harness.StartDaemonWithEnv(t, combineBin, tc.env)
			owner := d.APIClient(t, "owner")
			key := func(c *harness.APIClient) string {
				t.Helper()
				pub, priv, err := harness.GenerateSSHKey(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if c != nil {
					raw, err := os.ReadFile(pub)
					if err != nil {
						t.Fatal(err)
					}
					if code := status(t, c, "POST", "/api/v1/user/keys", map[string]any{"key": strings.TrimSpace(string(raw))}); code/100 != 2 {
						t.Fatalf("add key = %d", code)
					}
				}
				return "ssh -F /dev/null -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -i " + priv
			}
			const keyless = "ssh -F /dev/null -o PubkeyAuthentication=no -o PreferredAuthentications=keyboard-interactive -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
			bearer := func(name string) []string {
				return []string{"-c", "http.extraHeader=Authorization: Bearer " + d.SignJWT("uuid-"+name, name, name, "user")}
			}

			// Pushing makes the owner own the repositories, and runs the hooks.
			ownerSSH := key(owner)
			work := t.TempDir()
			harness.GitInit(t, work)
			harness.GitAddCommit(t, work, "a.txt", "a", "first")
			for _, repo := range []string{"open", "closed"} {
				push := exec.Command("git", "push", fmt.Sprintf("ssh://git@%s/%s", d.SSHAddr, repo), "main")
				push.Dir = work
				push.Env = append(os.Environ(), "GIT_SSH_COMMAND="+ownerSSH)
				if out, err := push.CombinedOutput(); err != nil {
					t.Fatalf("push %s: %v\n%s", repo, err, out)
				}
			}
			owner.UpdateRepo(t, "closed", map[string]any{"private": true})

			callers := map[string]struct {
				ssh  string
				args []string
			}{
				"http anonymous":  {},
				"http owner":      {args: bearer("owner")},
				"http other":      {args: bearer("other")},
				"ssh keyless":     {ssh: keyless},
				"ssh unknown key": {ssh: key(nil)},
				"ssh owner":       {ssh: ownerSSH},
				"ssh other":       {ssh: key(d.APIClient(t, "other"))},
			}
			for name, c := range callers {
				read := func(repo string) (bool, string) {
					url := fmt.Sprintf("http://%s/%s.git", d.HTTPAddr, repo)
					if c.ssh != "" {
						url = fmt.Sprintf("ssh://git@%s/%s", d.SSHAddr, repo)
					}
					ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
					defer cancel()
					cmd := exec.CommandContext(ctx, "git", append(c.args, "ls-remote", url)...)
					cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_SSH_COMMAND="+c.ssh)
					out, err := cmd.CombinedOutput()
					return err == nil, string(out)
				}
				want := tc.want[name]
				if ok, out := read("open"); ok != want.public {
					t.Errorf("%s reads public repo = %t, want %t: %s", name, ok, want.public, out)
				}
				if ok, out := read("closed"); ok != want.private {
					t.Errorf("%s reads private repo = %t, want %t: %s", name, ok, want.private, out)
				}
			}

			log, err := os.ReadFile(d.StderrPath())
			if err != nil || !strings.Contains(string(log), tc.log) {
				t.Errorf("daemon log lacks %q (%v):\n%s", tc.log, err, log)
			}
		})
	}
}

func TestInvalidAccessSettingsRefuseToStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		want string
		env  string
		args []string
	}{
		{want: "--allow-keyless: invalid value", args: []string{"--allow-keyless", "nope"}},
		{want: "--anon-access: invalid value", args: []string{"--anon-access", "public"}},
		{want: "COMBINE_ALLOW_KEYLESS: invalid value", env: "COMBINE_ALLOW_KEYLESS="},
		{want: "COMBINE_ANON_ACCESS: invalid value", env: "COMBINE_ANON_ACCESS=none"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, combineBin, append([]string{"daemon"}, tc.args...)...)
			cmd.Env = append(scrubbedEnviron(),
				"COMBINE_DATA_PATH="+dir,
				"COMBINE_DB_DATA_SOURCE="+filepath.Join(dir, "combine.db"),
				"COMBINE_SSH_LISTEN_ADDR="+harness.FreePort(),
				"COMBINE_HTTP_LISTEN_ADDR="+harness.FreePort(),
				"COMBINE_STATS_ENABLED=false",
			)
			if tc.env != "" {
				cmd.Env = append(cmd.Env, tc.env)
			}
			out, err := cmd.CombinedOutput()
			if err == nil || ctx.Err() != nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("daemon with a bad value: %v\n%s", err, out)
			}
		})
	}
}
