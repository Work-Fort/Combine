package backend

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestValidateAllowlistPattern_WildcardGuard(t *testing.T) {
	invalid := []string{"", "   ", "*", "**", "*/*", "?foo", "[a-z]*", "{a,b}*", "/main", "refs/heads/main", "a..b", "main branch"}
	for _, pat := range invalid {
		if err := ValidateAllowlistPattern(pat); !errors.Is(err, ErrUpstreamValidation) {
			t.Errorf("ValidateAllowlistPattern(%q) = %v, want ErrUpstreamValidation", pat, err)
		}
	}

	valid := []string{"main", "master", "v*", "release/*", "v[0-9]*"}
	for _, pat := range valid {
		if err := ValidateAllowlistPattern(pat); err != nil {
			t.Errorf("ValidateAllowlistPattern(%q) unexpected error: %v", pat, err)
		}
	}
}

func TestValidateUpstreamURL_SSRFAndHostPin(t *testing.T) {
	ctx := t.Context()
	allowed := []string{"github.com", "127.0.0.1"}

	blockedCases := []struct {
		name         string
		url          string
		allowedHosts []string
		allowPrivate bool
	}{
		{"file scheme", "file:///srv/git/repo.git", allowed, true},
		{"http scheme", "http://github.com/org/repo.git", allowed, false},
		{"inline https creds", "https://token@github.com/org/repo.git", allowed, false},
		{"unlisted host", "https://evil.example/org/repo.git", allowed, false},
		{"loopback v4", "https://127.0.0.1/org/repo.git", []string{"127.0.0.1"}, false},
		{"loopback v6", "https://[::1]/org/repo.git", []string{"::1"}, false},
		{"rfc1918 10", "https://10.0.0.5/org/repo.git", []string{"10.0.0.5"}, false},
		{"rfc1918 172", "https://172.16.1.2/org/repo.git", []string{"172.16.1.2"}, false},
		{"rfc1918 192", "https://192.168.1.10/org/repo.git", []string{"192.168.1.10"}, false},
		{"link local metadata", "https://169.254.169.254/latest", []string{"169.254.169.254"}, false},
		{"cgnat 100.64", "https://100.64.0.10/org/repo.git", []string{"100.64.0.10"}, false},
		{"ula ipv6", "https://[fc00::1]/org/repo.git", []string{"fc00::1"}, false},
		{"localhost hostname", "https://localhost/org/repo.git", []string{"localhost"}, false},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ValidateUpstreamURL(ctx, outbound.Resolver{}, tc.url, tc.allowedHosts, tc.allowPrivate, false); !errors.Is(err, ErrUpstreamValidation) {
				t.Fatalf("expected ErrUpstreamValidation for %s (%s), got %v", tc.name, tc.url, err)
			}
		})
	}

	// Explicit allowPrivate=true permits pinned loopback test server; SSH SCP-style host pinning works cleanly.
	host, scheme, err := ValidateUpstreamURL(ctx, outbound.Resolver{}, "https://127.0.0.1:8443/org/repo.git", []string{"127.0.0.1"}, true, false)
	if err != nil || host != "127.0.0.1" || scheme != "https" {
		t.Fatalf("expected pinned loopback with allowPrivate=true, got host=%q scheme=%q err=%v", host, scheme, err)
	}
	host, scheme, err = ValidateUpstreamURL(ctx, outbound.Resolver{}, "git@github.com:org/repo.git", []string{"github.com"}, true, false)
	if err != nil || host != "github.com" || scheme != "ssh" {
		t.Fatalf("expected SCP SSH github.com, got host=%q scheme=%q err=%v", host, scheme, err)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Tester",
		"GIT_AUTHOR_EMAIL=tester@example.com",
		"GIT_COMMITTER_NAME=Tester",
		"GIT_COMMITTER_EMAIL=tester@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func startTLSGitUpstream(t *testing.T, bareRepo string, expectedAuthHeader func() string) (repoURL, caCertPath string, getSeenAuth func() []string) {
	t.Helper()
	var mu sync.Mutex
	var auths []string

	pkt := func(s string) []byte {
		return []byte(fmt.Sprintf("%04x%s", len(s)+4, s))
	}

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth := r.Header.Get("Authorization")
		mu.Lock()
		auths = append(auths, gotAuth)
		mu.Unlock()
		if want := expectedAuthHeader(); want != "" && gotAuth != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/upstream.git/info/refs"):
			svc := r.URL.Query().Get("service")
			if svc != "git-upload-pack" && svc != "git-receive-pack" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			cmd := exec.CommandContext(r.Context(), "git", strings.TrimPrefix(svc, "git-"), "--stateless-rpc", "--advertise-refs", bareRepo)
			cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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

		case r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/upstream.git/git-upload-pack") || strings.HasSuffix(r.URL.Path, "/upstream.git/git-receive-pack")):
			svc := path.Base(r.URL.Path)
			cmd := exec.CommandContext(r.Context(), "git", strings.TrimPrefix(svc, "git-"), "--stateless-rpc", bareRepo)
			cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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
	}))
	t.Cleanup(srv.Close)

	caFile := filepath.Join(t.TempDir(), "upstream-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write CA pem: %v", err)
	}
	return srv.URL + "/upstream.git", caFile, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := make([]string, len(auths))
		copy(out, auths)
		return out
	}
}

func TestSelectiveUpstreamImportSyncAndPublish(t *testing.T) {
	ctx := t.Context()

	// Seed bare upstream repo with main, an upstream-only branch, and tag v0.1.0.
	upstreamBare := filepath.Join(t.TempDir(), "upstream.git")
	if _, err := git.InitWithRefFormat(ctx, upstreamBare, true, domain.RefFormatFiles); err != nil {
		t.Fatalf("init upstream bare: %v", err)
	}
	seedWork := filepath.Join(t.TempDir(), "seed")
	runTestGit(t, filepath.Dir(seedWork), "init", "-b", "main", seedWork)
	if err := os.WriteFile(filepath.Join(seedWork, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runTestGit(t, seedWork, "add", "README.md")
	runTestGit(t, seedWork, "commit", "-m", "initial")
	runTestGit(t, seedWork, "tag", "v0.1.0")
	runTestGit(t, seedWork, "remote", "add", "origin", upstreamBare)
	runTestGit(t, seedWork, "push", "origin", "main", "v0.1.0")

	runTestGit(t, seedWork, "checkout", "-b", "private/upstream-wip")
	if err := os.WriteFile(filepath.Join(seedWork, "wip.txt"), []byte("wip\n"), 0o644); err != nil {
		t.Fatalf("write wip: %v", err)
	}
	runTestGit(t, seedWork, "add", "wip.txt")
	runTestGit(t, seedWork, "commit", "-m", "upstream private wip")
	runTestGit(t, seedWork, "push", "origin", "private/upstream-wip")
	runTestGit(t, upstreamBare, "symbolic-ref", "HEAD", "refs/heads/main")

	tokenFile := filepath.Join(t.TempDir(), "gh-token")
	if err := os.WriteFile(tokenFile, []byte("ghp_initial_secret\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	var tokenMu sync.Mutex
	currentToken := "ghp_initial_secret"
	upstreamURL, caFile, seenAuth := startTLSGitUpstream(t, upstreamBare, func() string {
		tokenMu.Lock()
		defer tokenMu.Unlock()
		return "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+currentToken))
	})

	st, err := sqlite.Open("")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer st.Close() //nolint:errcheck

	dp := t.TempDir()
	be := New(ctx, st, BackendConfig{
		Ports:                testports.New(dp),
		Settings:             tokenFileSettings(t, st, filepath.Dir(tokenFile), tokenFile),
		UpstreamAllowedHosts: []string{"127.0.0.1"},
		UpstreamAllowPrivate: true,
		UpstreamCACert:       caFile,
	}, log.Default())

	// 1. Selective import: only main + v* tags fetched (not private/upstream-wip).
	repoRec, syncRes, err := be.ImportUpstreamRepository(ctx, "combine-test", nil, ImportUpstreamRequest{
		Name:           "combine-test",
		UpstreamURL:    upstreamURL,
		PublicBranches: []string{"main"},
		PublicTags:     []string{"v*"},
		SyncMode:       domain.UpstreamSyncManual,
	})
	if err != nil {
		t.Fatalf("ImportUpstreamRepository: %v", err)
	}
	if repoRec.UpstreamAllowTrunkPush {
		t.Fatal("expected AllowTrunkPush=false by default")
	}
	if len(syncRes.Branches) != 1 || len(syncRes.Tags) != 1 {
		t.Fatalf("unexpected imported refs: branches=%+v tags=%+v", syncRes.Branches, syncRes.Tags)
	}

	localRepo, err := be.OpenRepo("combine-test")
	if err != nil {
		t.Fatalf("OpenRepo: %v", err)
	}
	localHeads, err := localRepo.RefIDs(ctx, "refs/heads")
	if err != nil {
		t.Fatalf("RefIDs: %v", err)
	}
	if _, hasPrivate := localHeads["refs/heads/private/upstream-wip"]; hasPrivate {
		t.Fatal("private/upstream-wip should not have been imported")
	}
	if !be.IsProtectedTrunkBranch(ctx, repoRec, "main") {
		t.Fatal("expected main to be protected trunk branch when AllowTrunkPush=false")
	}

	// 2. Rotate server token dynamically; advance upstream main + add tag v0.2.0.
	tokenMu.Lock()
	currentToken = "ghp_rotated_secret"
	tokenMu.Unlock()
	if err := os.WriteFile(tokenFile, []byte("ghp_rotated_secret\n"), 0o600); err != nil {
		t.Fatalf("rotate token file: %v", err)
	}
	runTestGit(t, seedWork, "checkout", "main")
	if err := os.WriteFile(filepath.Join(seedWork, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatalf("update README: %v", err)
	}
	runTestGit(t, seedWork, "add", "README.md")
	runTestGit(t, seedWork, "commit", "-m", "v2")
	runTestGit(t, seedWork, "tag", "v0.2.0")
	runTestGit(t, seedWork, "push", "origin", "main", "v0.2.0")

	syncRes, err = be.SyncUpstream(ctx, "combine-test", SyncOptions{})
	if err != nil {
		t.Fatalf("SyncUpstream: %v", err)
	}
	if len(syncRes.Branches) != 1 || syncRes.Branches[0].Action != "fast_forwarded" {
		t.Fatalf("expected main fast_forwarded, got %+v", syncRes.Branches)
	}

	// 3. Create local scratch + feature branches inside Combine; promote ONLY feat/ship.
	localWork := filepath.Join(t.TempDir(), "local")
	runTestGit(t, filepath.Dir(localWork), "clone", repoDir(localRepo), localWork)
	runTestGit(t, localWork, "checkout", "-b", "wip/scratch")
	if err := os.WriteFile(filepath.Join(localWork, "scratch.txt"), []byte("local only\n"), 0o644); err != nil {
		t.Fatalf("write scratch: %v", err)
	}
	runTestGit(t, localWork, "add", "scratch.txt")
	runTestGit(t, localWork, "commit", "-m", "scratch")
	runTestGit(t, localWork, "push", "origin", "wip/scratch")

	runTestGit(t, localWork, "checkout", "main")
	runTestGit(t, localWork, "checkout", "-b", "feat/ship")
	if err := os.WriteFile(filepath.Join(localWork, "feat.txt"), []byte("ship\n"), 0o644); err != nil {
		t.Fatalf("write feat: %v", err)
	}
	runTestGit(t, localWork, "add", "feat.txt")
	runTestGit(t, localWork, "commit", "-m", "feat ship")
	runTestGit(t, localWork, "push", "origin", "feat/ship")

	// Trunk publish blocked when allow_trunk_push=false
	if _, err := be.PublishBranch(ctx, "combine-test", PublishBranchOptions{
		Branch:         "feat/ship",
		UpstreamBranch: "main",
		CallerIsAdmin:  true,
	}); !errors.Is(err, ErrTrunkProtected) {
		t.Fatalf("expected ErrTrunkProtected pushing to main, got %v", err)
	}

	// Feature branch publish promotes ONLY feat/ship
	pubRes, err := be.PublishBranch(ctx, "combine-test", PublishBranchOptions{
		Branch: "feat/ship",
	})
	if err != nil {
		t.Fatalf("PublishBranch feat/ship: %v", err)
	}
	if !pubRes.Pushed || pubRes.UpstreamBranch != "feat/ship" {
		t.Fatalf("unexpected PublishResult: %+v", pubRes)
	}

	upRepo, err := git.Open(upstreamBare)
	if err != nil {
		t.Fatalf("open upstream bare: %v", err)
	}
	upHeads, err := upRepo.RefIDs(ctx, "refs/heads")
	if err != nil {
		t.Fatalf("upstream RefIDs: %v", err)
	}
	if _, ok := upHeads["refs/heads/feat/ship"]; !ok {
		t.Fatal("expected feat/ship on upstream")
	}
	if _, ok := upHeads["refs/heads/wip/scratch"]; ok {
		t.Fatal("wip/scratch must remain strictly local inside Combine")
	}

	// Verify rotated auth header was actually sent to upstream.
	if len(seenAuth()) == 0 {
		t.Fatal("expected authenticated HTTP requests to upstream")
	}

	// 4. Tag conflict guard: if local v0.3.0 points elsewhere, upstream v0.3.0 returns ErrUpstreamConflict.
	featOID, _ := localRepo.RefID("refs/heads/feat/ship")
	if err := localRepo.UpdateRefCAS(ctx, "refs/tags/v0.3.0", featOID, domain.ZeroOID); err != nil {
		t.Fatalf("create conflicting local tag: %v", err)
	}
	runTestGit(t, seedWork, "tag", "v0.3.0")
	runTestGit(t, seedWork, "push", "origin", "v0.3.0")
	if _, err := be.SyncUpstream(ctx, "combine-test", SyncOptions{}); !errors.Is(err, ErrUpstreamConflict) {
		t.Fatalf("expected ErrUpstreamConflict for differing tag v0.3.0, got %v", err)
	}
	gotTag, _ := localRepo.RefID("refs/tags/v0.3.0")
	if gotTag != featOID {
		t.Fatalf("conflicting local tag v0.3.0 was overwritten: got %s want %s", gotTag, featOID)
	}
}
