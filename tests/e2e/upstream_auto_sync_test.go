package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/combine-e2e/harness"
)

// A repository whose sync mode is auto picks up a new upstream tag without
// anyone syncing it; a manual one does not.
func TestUpstreamAutoSync(t *testing.T) {
	t.Parallel()
	upstreamBare := filepath.Join(t.TempDir(), "upstream.git")
	seedWork := filepath.Join(t.TempDir(), "seed")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := runGitE2E(t, dir, nil, args...)
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}
	commit := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(seedWork, "README.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		git(seedWork, "add", "README.md")
		git(seedWork, "commit", "-m", content)
	}
	git(filepath.Dir(upstreamBare), "init", "--bare", upstreamBare)
	git(filepath.Dir(seedWork), "init", "-b", "main", seedWork)
	commit("v1\n")
	git(seedWork, "tag", "v0.1.0")
	git(seedWork, "remote", "add", "origin", upstreamBare)
	git(seedWork, "push", "origin", "main", "v0.1.0")
	git(upstreamBare, "symbolic-ref", "HEAD", "refs/heads/main")

	tokenFile := filepath.Join(t.TempDir(), "gh-token")
	const serverTok = "ghp_e2e_auto_sync_token"
	if err := os.WriteFile(tokenFile, []byte(serverTok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+serverTok))
	upstreamURL, caPath, _ := startE2EUpstreamServer(t, upstreamBare, wantAuth)

	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + caPath,
		"COMBINE_UPSTREAM_TOKEN_FILE=" + tokenFile,
		// Values from the environment are not bound by the one minute minimum.
		"COMBINE_JOBS_UPSTREAM_SYNC=@every 1s",
	})
	tok := d.SignJWT("user-alice", "alice", "Alice", "user")
	for name, mode := range map[string]string{"auto-repo": "auto", "manual-repo": "manual"} {
		code, body := doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/import", map[string]any{
			"name": name, "upstream_url": upstreamURL, "sync_mode": mode,
			"public_branches": []string{"main"}, "public_tags": []string{"v*"},
		})
		if code != http.StatusCreated {
			t.Fatalf("import %s: %d %s", name, code, body)
		}
	}

	code, body := doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/user/tokens", map[string]any{
		"name": "e2e-auto-sync", "scopes": []string{"repo:read"}, "expires_in_days": 1,
	})
	if code != http.StatusCreated {
		t.Fatalf("create token: %d %s", code, body)
	}
	var gitTok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &gitTok); err != nil || gitTok.Token == "" {
		t.Fatalf("decode token: %v %s", err, body)
	}
	refs := func(repo string) string {
		t.Helper()
		return git(t.TempDir(), "ls-remote", fmt.Sprintf("http://alice:%s@%s/%s.git", gitTok.Token, d.HTTPAddr, repo))
	}

	// Upstream releases v0.2.0.
	commit("v2\n")
	git(seedWork, "tag", "v0.2.0")
	git(seedWork, "push", "origin", "main", "v0.2.0")
	head := strings.TrimSpace(git(seedWork, "rev-parse", "HEAD"))

	var got string
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if got = refs("auto-repo"); strings.Contains(got, "refs/tags/v0.2.0") && strings.Contains(got, head+"\trefs/heads/main") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("auto-repo did not pick up v0.2.0 and main %s:\n%s", head, got)
		}
	}
	code, body = doCombineAPI(t, d, tok, http.MethodGet, "/api/v1/repos/auto-repo/upstream", nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"last_sync_status":"ok"`) {
		t.Errorf("auto-repo upstream = %d %s", code, body)
	}

	// Several sweeps later the manual repository still has what it imported.
	time.Sleep(3 * time.Second)
	if got := refs("manual-repo"); strings.Contains(got, "v0.2.0") || strings.Contains(got, head) {
		t.Fatalf("manual-repo was synced:\n%s", got)
	}
}
