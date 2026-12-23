package e2e

import (
	"bytes"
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
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

func runGitE2E(t *testing.T, dir string, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// gitUpstreamHandler serves bareRepo over smart HTTP as /upstream.git. It reports
// the Authorization header of each request to seenAuth.
func gitUpstreamHandler(bareRepo, wantAuth string, seenAuth func(string)) http.HandlerFunc {
	pkt := func(s string) []byte {
		return []byte(fmt.Sprintf("%04x%s", len(s)+4, s))
	}

	return func(w http.ResponseWriter, r *http.Request) {
		gotAuth := r.Header.Get("Authorization")
		seenAuth(gotAuth)
		if wantAuth != "" && gotAuth != wantAuth {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/upstream.git/info/refs":
			svc := r.URL.Query().Get("service")
			if svc != "git-upload-pack" && svc != "git-receive-pack" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			cmd := exec.CommandContext(r.Context(), "git", strings.TrimPrefix(svc, "git-"), "--stateless-rpc", "--advertise-refs", bareRepo)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
			out, err := cmd.Output()
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-advertisement", svc))
			var body bytes.Buffer
			body.Write(pkt("# service=" + svc + "\n"))
			body.WriteString("0000")
			body.Write(out)
			_, _ = w.Write(body.Bytes())

		case r.Method == http.MethodPost && (r.URL.Path == "/upstream.git/git-upload-pack" || r.URL.Path == "/upstream.git/git-receive-pack"):
			svc := strings.TrimPrefix(r.URL.Path, "/upstream.git/")
			cmd := exec.CommandContext(r.Context(), "git", strings.TrimPrefix(svc, "git-"), "--stateless-rpc", bareRepo)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
			cmd.Stdin = r.Body
			var out bytes.Buffer
			cmd.Stdout = &out
			if err := cmd.Run(); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-result", svc))
			_, _ = w.Write(out.Bytes())

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func startE2EUpstreamServer(t *testing.T, bareRepo, wantAuth string) (repoURL, caFile string, getSeenAuth func() []string) {
	t.Helper()
	var mu sync.Mutex
	var auths []string

	srv := httptest.NewTLSServer(gitUpstreamHandler(bareRepo, wantAuth, func(auth string) {
		mu.Lock()
		defer mu.Unlock()
		auths = append(auths, auth)
	}))
	t.Cleanup(srv.Close)

	caPath := filepath.Join(t.TempDir(), "upstream-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}
	return srv.URL + "/upstream.git", caPath, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(auths))
		copy(out, auths)
		return out
	}
}

func doCombineAPI(t *testing.T, d *harness.Daemon, tok, method, path string, body any) (int, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+d.HTTPAddr+path, bodyReader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func TestSelectiveUpstreamSyncAndPublish(t *testing.T) {
	t.Parallel()
	// 1. Create bare upstream repo seeded with main and v0.1.0.
	upstreamBare := filepath.Join(t.TempDir(), "upstream.git")
	if out, err := runGitE2E(t, filepath.Dir(upstreamBare), nil, "init", "--bare", upstreamBare); err != nil {
		t.Fatalf("init upstream bare: %v\n%s", err, out)
	}
	seedWork := filepath.Join(t.TempDir(), "seed")
	if out, err := runGitE2E(t, filepath.Dir(seedWork), nil, "init", "-b", "main", seedWork); err != nil {
		t.Fatalf("init seed work: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(seedWork, "README.md"), []byte("upstream v1\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if _, err := runGitE2E(t, seedWork, nil, "add", "README.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitE2E(t, seedWork, nil, "commit", "-m", "init v1"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitE2E(t, seedWork, nil, "tag", "v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGitE2E(t, seedWork, nil, "remote", "add", "origin", upstreamBare); err != nil {
		t.Fatal(err)
	}
	if out, err := runGitE2E(t, seedWork, nil, "push", "origin", "main", "v0.1.0"); err != nil {
		t.Fatalf("push seed: %v\n%s", err, out)
	}
	_, _ = runGitE2E(t, upstreamBare, nil, "symbolic-ref", "HEAD", "refs/heads/main")

	tokenFile := filepath.Join(t.TempDir(), "gh-token")
	const serverTok = "ghp_e2e_server_token"
	if err := os.WriteFile(tokenFile, []byte(serverTok+"\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+serverTok))
	upstreamURL, caPath, seenAuth := startE2EUpstreamServer(t, upstreamBare, wantAuth)

	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + caPath,
		"COMBINE_UPSTREAM_TOKEN_FILE=" + tokenFile,
	})
	tok := d.SignJWT("user-alice", "alice", "Alice", "user")

	// 2. Negative guard assertions on import (wildcard and un-allowlisted host).
	code, body := doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/import", map[string]any{
		"name":            "bad-wildcard",
		"upstream_url":    upstreamURL,
		"public_branches": []string{"*"},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 on wildcard branch, got %d: %s", code, body)
	}

	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/import", map[string]any{
		"name":         "bad-host",
		"upstream_url": "https://unlisted.example/org/repo.git",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 on un-allowlisted host, got %d: %s", code, body)
	}

	// 3. Import cleanly with default allow_trunk_push=false.
	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/import", map[string]any{
		"name":            "sync-repo",
		"upstream_url":    upstreamURL,
		"public_branches": []string{"main"},
		"public_tags":     []string{"v*"},
	})
	if code != http.StatusCreated {
		t.Fatalf("expected 201 on import, got %d: %s", code, body)
	}

	// Create a scoped cbk_ API token for HTTP Git Basic Auth writes.
	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/user/tokens", map[string]any{
		"name":            "e2e-git",
		"scopes":          []string{"repo:read", "repo:write"},
		"expires_in_days": 1,
	})
	if code != http.StatusCreated {
		t.Fatalf("expected 201 creating git API token, got %d: %s", code, body)
	}
	var gitTokResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &gitTokResp); err != nil || gitTokResp.Token == "" {
		t.Fatalf("decode git API token: err=%v body=%s", err, body)
	}

	// Clone via Combine HTTP using alice's scoped cbk_ token.
	combineRepoURL := fmt.Sprintf("http://alice:%s@%s/sync-repo.git", gitTokResp.Token, d.HTTPAddr)
	localWork := filepath.Join(t.TempDir(), "local")
	if out, err := runGitE2E(t, filepath.Dir(localWork), nil, "clone", combineRepoURL, localWork); err != nil {
		t.Fatalf("clone from combine: %v\n%s", err, out)
	}

	// 4. Trunk protection check: direct push to Combine main is rejected by pre-receive.
	if err := os.WriteFile(filepath.Join(localWork, "README.md"), []byte("bad direct trunk push\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = runGitE2E(t, localWork, nil, "add", "README.md")
	_, _ = runGitE2E(t, localWork, nil, "commit", "-m", "direct trunk push")
	if out, err := runGitE2E(t, localWork, nil, "push", "origin", "main"); err == nil {
		t.Fatalf("expected direct push to protected Combine main to fail, succeeded:\n%s", out)
	} else if !strings.Contains(out, "trunk protection:") {
		t.Fatalf("expected trunk protection rejection on main push, got: %v\n%s", err, out)
	}

	// Reset main and create local scratchpad + integration + feature branches.
	_, _ = runGitE2E(t, localWork, nil, "reset", "--hard", "origin/main")
	_, _ = runGitE2E(t, localWork, nil, "checkout", "-b", "wip/scratch")
	_ = os.WriteFile(filepath.Join(localWork, "scratch.txt"), []byte("scratch\n"), 0o644)
	_, _ = runGitE2E(t, localWork, nil, "add", "scratch.txt")
	_, _ = runGitE2E(t, localWork, nil, "commit", "-m", "scratch")
	if out, err := runGitE2E(t, localWork, nil, "push", "origin", "wip/scratch"); err != nil {
		t.Fatalf("push wip/scratch: %v\n%s", err, out)
	}

	_, _ = runGitE2E(t, localWork, nil, "checkout", "main")
	_, _ = runGitE2E(t, localWork, nil, "checkout", "-b", "feat/pr-ready")
	_ = os.WriteFile(filepath.Join(localWork, "feature.txt"), []byte("feature\n"), 0o644)
	_, _ = runGitE2E(t, localWork, nil, "add", "feature.txt")
	_, _ = runGitE2E(t, localWork, nil, "commit", "-m", "feature commit")
	if out, err := runGitE2E(t, localWork, nil, "push", "origin", "feat/pr-ready"); err != nil {
		t.Fatalf("push feat/pr-ready: %v\n%s", err, out)
	}

	// Local PR targeting protected main returns 409 Conflict.
	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/sync-repo/pulls", map[string]any{
		"title":         "Blocked trunk PR",
		"source_branch": "feat/pr-ready",
		"target_branch": "main",
	})
	if code != http.StatusCreated {
		t.Fatalf("create PR: %d %s", code, body)
	}
	var prResp struct {
		Number int64 `json:"number,string"`
	}
	if err := json.Unmarshal(body, &prResp); err != nil {
		t.Fatalf("decode PR: %v: %s", err, body)
	}
	code, body = doCombineAPI(t, d, tok, http.MethodPost, fmt.Sprintf("/api/v1/repos/sync-repo/pulls/%d/merge", prResp.Number), map[string]any{
		"merge_method": "merge",
	})
	if code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict merging local PR into protected trunk main, got %d: %s", code, body)
	}

	// 5. Explicit feature branch promotion (`upstream/publish`): trunk publish refused (403); feature succeeds.
	code, _ = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/sync-repo/upstream/publish", map[string]any{
		"branch":          "feat/pr-ready",
		"upstream_branch": "main",
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden publishing to trunk main, got %d", code)
	}

	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/sync-repo/upstream/publish", map[string]any{
		"branch": "feat/pr-ready",
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 publishing feat/pr-ready, got %d: %s", code, body)
	}

	// Rewrite the published branch: a plain publish conflicts, a lease updates it.
	oldSHA, _ := runGitE2E(t, localWork, nil, "rev-parse", "HEAD")
	oldSHA = strings.TrimSpace(oldSHA)
	_, _ = runGitE2E(t, localWork, nil, "commit", "--amend", "-m", "reworded feature commit")
	newSHA, _ := runGitE2E(t, localWork, nil, "rev-parse", "HEAD")
	newSHA = strings.TrimSpace(newSHA)
	if out, err := runGitE2E(t, localWork, nil, "push", "--force", "origin", "feat/pr-ready"); err != nil {
		t.Fatalf("push rewritten feat/pr-ready: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		lease  any
		target string
		want   int
	}{
		{nil, "feat/pr-ready", http.StatusConflict},
		{"", "feat/pr-ready", http.StatusBadRequest},
		{oldSHA[:12], "feat/pr-ready", http.StatusBadRequest},
		{newSHA, "feat/pr-ready", http.StatusConflict},
		{oldSHA, "main", http.StatusForbidden},
		{oldSHA, "feat/pr-ready", http.StatusOK},
	} {
		req := map[string]any{"branch": "feat/pr-ready", "upstream_branch": tc.target}
		if tc.lease != nil {
			req["force_with_lease"] = tc.lease
		}
		code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/sync-repo/upstream/publish", req)
		if code != tc.want {
			t.Fatalf("publish to %s with lease %v = %d, want %d: %s", tc.target, tc.lease, code, tc.want, body)
		}
	}
	if got, _ := runGitE2E(t, upstreamBare, nil, "rev-parse", "refs/heads/feat/pr-ready"); strings.TrimSpace(got) != newSHA {
		t.Fatalf("upstream feat/pr-ready = %q, want %s", got, newSHA)
	}

	// Verify ONLY feat/pr-ready reached upstream (wip/scratch stays strictly local inside Combine).
	upRefs, err := runGitE2E(t, upstreamBare, nil, "for-each-ref", "--format=%(refname)", "refs/heads")
	if err != nil {
		t.Fatalf("upstream for-each-ref: %v", err)
	}
	if !strings.Contains(upRefs, "refs/heads/feat/pr-ready") {
		t.Fatalf("expected refs/heads/feat/pr-ready on upstream, got:\n%s", upRefs)
	}
	if strings.Contains(upRefs, "refs/heads/wip/scratch") {
		t.Fatalf("wip/scratch leaked to upstream:\n%s", upRefs)
	}
	if len(seenAuth()) == 0 {
		t.Fatal("expected upstream server to receive Basic server token header")
	}

	// 6. Simulate upstream GitHub merging feat/pr-ready -> main + tagging v0.2.0; sync into Combine.
	_, _ = runGitE2E(t, seedWork, nil, "fetch", "origin")
	_, _ = runGitE2E(t, seedWork, nil, "checkout", "main")
	_, _ = runGitE2E(t, seedWork, nil, "merge", "--no-ff", "origin/feat/pr-ready", "-m", "Merge feat/pr-ready on GitHub")
	_, _ = runGitE2E(t, seedWork, nil, "tag", "v0.2.0")
	if out, err := runGitE2E(t, seedWork, nil, "push", "origin", "main", "v0.2.0"); err != nil {
		t.Fatalf("upstream merge push: %v\n%s", err, out)
	}

	code, body = doCombineAPI(t, d, tok, http.MethodPost, "/api/v1/repos/sync-repo/sync", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("expected 200 on inbound sync, got %d: %s", code, body)
	}
	if out, err := runGitE2E(t, localWork, nil, "fetch", "origin", "--tags"); err != nil {
		t.Fatalf("fetch synced combine tags: %v\n%s", err, out)
	}
	if out, err := runGitE2E(t, localWork, nil, "tag", "-l", "v0.2.0"); err != nil || out != "v0.2.0" {
		t.Fatalf("expected synced tag v0.2.0 in Combine, got %q (err=%v)", out, err)
	}

	// 7. Unpublish the merged feature branch on the upstream; Combine keeps it.
	unpublish := "/api/v1/repos/sync-repo/upstream/unpublish"
	for _, tc := range []struct {
		req  map[string]any
		want int
	}{
		{map[string]any{"upstream_branch": "feat/pr-ready"}, http.StatusBadRequest},
		{map[string]any{"upstream_branch": "feat/pr-ready", "expected_sha": newSHA[:12]}, http.StatusBadRequest},
		{map[string]any{"upstream_branch": "feat/pr-ready", "expected_sha": oldSHA}, http.StatusConflict},
		{map[string]any{"upstream_branch": "main", "expected_sha": newSHA}, http.StatusForbidden},
		{map[string]any{"upstream_branch": "refs/tags/v0.2.0", "expected_sha": newSHA}, http.StatusBadRequest},
		{map[string]any{"upstream_branch": "feat/pr-ready", "expected_sha": newSHA, "dry_run": true}, http.StatusOK},
	} {
		if code, body = doCombineAPI(t, d, tok, http.MethodPost, unpublish, tc.req); code != tc.want {
			t.Fatalf("unpublish %v = %d, want %d: %s", tc.req, code, tc.want, body)
		}
	}
	if got, _ := runGitE2E(t, upstreamBare, nil, "rev-parse", "refs/heads/feat/pr-ready"); strings.TrimSpace(got) != newSHA {
		t.Fatalf("upstream feat/pr-ready after refused and dry-run unpublishes = %q, want %s", got, newSHA)
	}

	var unpub struct {
		Commit      string `json:"commit"`
		Deleted     bool   `json:"deleted"`
		AlreadyGone bool   `json:"already_gone"`
	}
	code, body = doCombineAPI(t, d, tok, http.MethodPost, unpublish, map[string]any{"upstream_branch": "feat/pr-ready", "expected_sha": newSHA})
	if err := json.Unmarshal(body, &unpub); code != http.StatusOK || err != nil || !unpub.Deleted || unpub.Commit != newSHA {
		t.Fatalf("unpublish = %d %s (err=%v)", code, body, err)
	}
	if upRefs, _ = runGitE2E(t, upstreamBare, nil, "for-each-ref", "--format=%(refname)", "refs/heads"); strings.Contains(upRefs, "feat/pr-ready") {
		t.Fatalf("feat/pr-ready still on upstream:\n%s", upRefs)
	}
	if out, err := runGitE2E(t, localWork, nil, "ls-remote", "origin", "refs/heads/feat/pr-ready"); err != nil || !strings.HasPrefix(out, newSHA) {
		t.Fatalf("Combine feat/pr-ready after unpublish = %q (err=%v), want %s", out, err, newSHA)
	}
	code, body = doCombineAPI(t, d, tok, http.MethodPost, unpublish, map[string]any{"upstream_branch": "feat/pr-ready", "expected_sha": newSHA})
	if err := json.Unmarshal(body, &unpub); code != http.StatusOK || err != nil || !unpub.AlreadyGone || unpub.Deleted {
		t.Fatalf("second unpublish = %d %s (err=%v), want already gone", code, body, err)
	}
}
