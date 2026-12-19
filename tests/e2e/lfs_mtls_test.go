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

// An agent pushes and pulls LFS files over the mTLS listener. git-lfs ignores
// GIT_SSL_CERT and friends, so the agent configures http.<url>.sslCert and the
// like, and Combine must hand out transfer links to the mTLS listener.
func TestLFSOverMTLS(t *testing.T) {
	t.Parallel()
	const boss = "5a0c1f0e-6b1d-4a6e-9f39-0000000000b1"
	ca := harness.NewCA(t)
	combineCert, combineKey := ca.Issue(t, "combine")
	mtlsAddr := harness.FreePort()
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_SUPER_ADMIN=" + boss,
		"COMBINE_MTLS_ADDR=" + mtlsAddr, "COMBINE_MTLS_CERT=" + combineCert,
		"COMBINE_MTLS_KEY=" + combineKey, "COMBINE_MTLS_CLIENT_CA=" + ca.File,
	})
	root := harness.NewAPIClient(d.HTTPAddr, d.SignJWT(boss, "boss", "boss", "id-token"))
	root.CreateRepo(t, "app", false)
	if got := status(t, root, "PUT", "/api/v1/policy", map[string]any{"combine": []any{
		map[string]any{"repo": "app", "principals": []string{"bot"}, "capabilities": []string{"repo:read", "repo:write"}},
	}}); got != http.StatusOK {
		t.Fatalf("PUT /policy = %d", got)
	}

	botCert, botKey := ca.Issue(t, "bot")
	mtlsURL := "https://" + mtlsAddr
	// Only these settings, no GIT_SSL_* variables, so git-lfs gets them too.
	sslConfig := []string{
		"-c", "http." + mtlsURL + "/.sslCert=" + botCert,
		"-c", "http." + mtlsURL + "/.sslKey=" + botKey,
		"-c", "http." + mtlsURL + "/.sslCAInfo=" + ca.File,
		"-c", "lfs.transfer.maxretries=1",
	}
	git := func(dir string, args ...string) error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append(sslConfig, args...)...)
		cmd.Dir = dir
		cmd.Env = append(scrubbedEnviron(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		t.Logf("git %v: %v\n%s", args, err, out)
		return err
	}
	mustGit := func(dir string, args ...string) {
		t.Helper()
		if err := git(dir, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	push := func(branch string) (content []byte, err error) {
		t.Helper()
		dir := t.TempDir()
		harness.GitInit(t, dir)
		mustGit(dir, "lfs", "install", "--local")
		mustGit(dir, "lfs", "track", "*.bin")
		content = bytes.Repeat([]byte(branch+"\n"), 100)
		if err := os.WriteFile(filepath.Join(dir, "data.bin"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		harness.GitAddCommit(t, dir, "data.bin", "", "add data")
		harness.GitAddRemote(t, dir, "origin", mtlsURL+"/app.git")
		return content, git(dir, "push", "origin", "HEAD:refs/heads/"+branch)
	}
	unreachable := "http://" + harness.FreePort()

	// Without an mTLS URL the links go to the public URL, and the daemon says
	// what to set.
	d.Restart(t, "COMBINE_HTTP_PUBLIC_URL="+unreachable)
	if _, err := push("feat/fallback"); err == nil {
		t.Error("LFS push over mTLS succeeded with links to an unreachable public URL")
	}
	if log := d.Log(t); strings.Count(log, "set mtls.public_url") != 1 {
		t.Errorf("want one warning naming mtls.public_url, log:\n%s", log)
	}

	d.Restart(t, "COMBINE_MTLS_PUBLIC_URL="+mtlsURL)
	content, err := push("feat/mtls")
	if err != nil {
		t.Fatal("LFS push over mTLS failed")
	}
	clone := filepath.Join(t.TempDir(), "clone")
	mustGit(".", "clone", "--branch", "feat/mtls", mtlsURL+"/app.git", clone)
	mustGit(clone, "lfs", "install", "--local")
	mustGit(clone, "lfs", "pull")
	if got, err := os.ReadFile(filepath.Join(clone, "data.bin")); err != nil || !bytes.Equal(got, content) {
		t.Errorf("cloned %d bytes, %v, want %d", len(got), err, len(content))
	}

	// The batch API hands out links to the mTLS URL, whatever the Host header.
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: ca.TLSConfig(t, botCert, botKey)}, Timeout: 30 * time.Second}
	for _, host := range []string{mtlsAddr, "evil.example"} {
		for _, link := range mtlsLFSLinks(t, client, mtlsURL, host) {
			if !strings.HasPrefix(link, mtlsURL+"/app.git/info/lfs/objects/basic/") {
				t.Errorf("Host %q: link %q, want one to %s", host, link, mtlsURL)
			}
		}
	}
	// The main listener keeps the public URL.
	expectLFSLinks(t, "http://"+d.HTTPAddr, d.HTTPAddr, "app", "Bearer "+d.SignJWT(boss, "boss", "boss", "id-token"), unreachable)
}

// mtlsLFSLinks asks the mTLS listener at base for upload links, sending host as
// the Host header, and returns them.
func mtlsLFSLinks(t *testing.T, client *http.Client, base, host string) []string {
	t.Helper()
	body := `{"operation":"upload","objects":[{"oid":"` + strings.Repeat("cd", 32) + `","size":1}]}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/app.git/info/lfs/objects/batch", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Accept", "application/vnd.git-lfs+json")
	req.Header.Set("Content-Type", "application/vnd.git-lfs+json")
	resp, err := client.Do(req)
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
