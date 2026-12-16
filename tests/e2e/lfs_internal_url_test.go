package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// lfsLinks asks base for upload links, sending host as the Host header, and
// returns them.
func lfsLinks(t *testing.T, base, host, repo, authorization string) []string {
	t.Helper()
	body := `{"operation":"upload","objects":[{"oid":"` + strings.Repeat("ab", 32) + `","size":1}]}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/"+repo+".git/info/lfs/objects/batch", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Accept", "application/vnd.git-lfs+json")
	req.Header.Set("Content-Type", "application/vnd.git-lfs+json")
	req.Header.Set("Authorization", authorization)
	// A proxy's header is no more trusted than an unlisted Host.
	req.Header.Set("X-Forwarded-Host", "evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var batch struct {
		Objects []struct {
			Actions map[string]struct{ Href string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&batch); err != nil || resp.StatusCode != http.StatusOK || len(batch.Objects) != 1 {
		t.Fatalf("batch with Host %q = %d, %v, %+v", host, resp.StatusCode, err, batch)
	}
	actions := batch.Objects[0].Actions
	return []string{actions["upload"].Href, actions["verify"].Href}
}

func expectLFSLinks(t *testing.T, base, host, repo, authorization, want string) {
	t.Helper()
	for _, link := range lfsLinks(t, base, host, repo, authorization) {
		if !strings.HasPrefix(link, want+"/"+repo+".git/info/lfs/objects/basic/") {
			t.Errorf("Host %q: link %q, want one to %s", host, link, want)
		}
	}
}

// A worker pushes and clones LFS files through an internal URL that differs from
// the public one.
func TestLFSInternalURL(t *testing.T) {
	t.Parallel()
	idp, stopIdP, sign := harness.StartJWKSStub()
	defer stopIdP()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_OIDC_ISSUER=", "COMBINE_OIDC_CLIENT_ID=",
		"COMBINE_LOCAL_MODE=true", "COMBINE_SEED_FILE=" + writeLocalSeed(t, "http://"+idp, "http://"+idp+"/jwks", nil),
	})
	harness.NewAPIClient(d.HTTPAddr, sign("uuid-localuser", "localuser", "Local User", "user")).CreateRepo(t, "app", false)
	resp := harness.NewAPIClient(d.HTTPAddr, seededFlowKey).DoRequest(t, "POST", "/api/v1/api-keys", map[string]any{
		"name": "wi-1", "principal": "local-worker-wi-1", "scopes": []string{"repo:read", "repo:write"},
	})
	var worker struct{ Key string }
	err := json.NewDecoder(resp.Body).Decode(&worker)
	resp.Body.Close()
	if err != nil || worker.Key == "" {
		t.Fatalf("create worker key = %d, %v", resp.StatusCode, err)
	}

	git := func(dir string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{
			"-c", "http.extraHeader=Authorization: Bearer " + worker.Key,
			"-c", "lfs.transfer.maxretries=1",
		}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	pushAndClone := func(base, branch string) {
		t.Helper()
		dir := t.TempDir()
		harness.GitInit(t, dir)
		git(dir, "lfs", "install", "--local")
		git(dir, "lfs", "track", "*.bin")
		// New content each time, so that the file is uploaded.
		content := bytes.Repeat([]byte(branch+"\n"), 100)
		if err := os.WriteFile(filepath.Join(dir, "data.bin"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		harness.GitAddCommit(t, dir, "data.bin", "", "add data")
		harness.GitAddRemote(t, dir, "origin", base+"/app.git")
		git(dir, "push", "origin", "HEAD:refs/heads/"+branch)

		clone := filepath.Join(t.TempDir(), "clone")
		git(".", "clone", "--branch", branch, base+"/app.git", clone)
		git(clone, "lfs", "install", "--local")
		git(clone, "lfs", "pull")
		got, err := os.ReadFile(filepath.Join(clone, "data.bin"))
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("%s: cloned %d bytes, %v, want %d", branch, len(got), err, len(content))
		}
	}

	direct := "http://" + d.HTTPAddr
	internal := "http://localhost:" + sshPort(d.HTTPAddr)
	unreachable := "http://" + harness.FreePort()
	auth := "Bearer " + worker.Key

	d.Restart(t, "COMBINE_HTTP_PUBLIC_URL="+unreachable, "COMBINE_HTTP_INTERNAL_URLS="+internal)
	pushAndClone(internal, "feat/internal")
	expectLFSLinks(t, direct, strings.ToUpper(strings.TrimPrefix(internal, "http://")), "app", auth, internal)
	for _, host := range []string{"evil.example", "localhost", d.HTTPAddr} {
		expectLFSLinks(t, direct, host, "app", auth, unreachable)
	}

	d.Restart(t, "COMBINE_HTTP_PUBLIC_URL="+direct)
	pushAndClone(direct, "feat/public")
	expectLFSLinks(t, direct, d.HTTPAddr, "app", auth, direct)
	pushAndClone(internal, "feat/internal-again")
}

// Tokens issued over SSH name the public URL as issuer, and work at any address.
func TestLFSTokenAtInternalURL(t *testing.T) {
	t.Parallel()
	d := harness.StartDaemon(t, combineBin)
	d.APIClient(t, "testuser").CreateRepo(t, "app", false)
	direct, internal := "http://"+d.HTTPAddr, "http://combine:23232"
	d.Restart(t, "COMBINE_HTTP_INTERNAL_URLS="+internal)

	out, err := exec.CommandContext(t.Context(), "ssh", "-F", "/dev/null", "-i", d.PrivKeyPath, "-p", sshPort(d.SSHAddr),
		"-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
		"127.0.0.1", "git-lfs-authenticate", "app", "upload").Output()
	if err != nil {
		t.Fatal(err)
	}
	var granted struct {
		Href   string
		Header map[string]string
	}
	if err := json.Unmarshal(out, &granted); err != nil {
		t.Fatal(err)
	}
	if want := direct + "/app.git/info/lfs"; granted.Href != want {
		t.Errorf("href = %q, want %q", granted.Href, want)
	}
	expectLFSLinks(t, direct, "combine:23232", "app", granted.Header["Authorization"], internal)
	expectLFSLinks(t, direct, d.HTTPAddr, "app", granted.Header["Authorization"], direct)
}

func TestInvalidInternalURLRefusesToStart(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"combine:23232", "ftp://combine", "http://", "http://u:p@combine", "http://combine?a=b", "http://combine#a"} {
		dir := t.TempDir()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, combineBin, "daemon", "--http-internal-urls", bad)
		cmd.Env = append(scrubbedEnviron(),
			"COMBINE_DATA_PATH="+dir,
			"COMBINE_DB_DATA_SOURCE="+filepath.Join(dir, "combine.db"),
			"COMBINE_SSH_LISTEN_ADDR="+harness.FreePort(),
			"COMBINE_HTTP_LISTEN_ADDR="+harness.FreePort(),
			"COMBINE_STATS_ENABLED=false",
		)
		out, err := cmd.CombinedOutput()
		if err == nil || ctx.Err() != nil || !strings.Contains(string(out), "--http-internal-urls: entry 1 ") {
			t.Errorf("%q: daemon = %v:\n%s", bad, err, out)
		}
		cancel()
	}
}
