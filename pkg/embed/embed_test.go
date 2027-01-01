package embed

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/go-jose/go-jose/v4"
)

// The hooks of a push start this test binary again.
func TestMain(m *testing.M) {
	if code, ok := RunGitCommand(os.Args); ok {
		os.Exit(code)
	}
	// Hooks that are built with the race detector wait for a second at the end otherwise.
	if os.Getenv("GORACE") == "" {
		_ = os.Setenv("GORACE", "atexit_sleep_ms=50")
	}
	os.Exit(m.Run())
}

// idp signs tokens and serves the key to check them.
type idp struct {
	signer jose.Signer
	url    string
}

func newIDP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwk := jose.JSONWebKey{Key: key, KeyID: "test", Algorithm: string(jose.RS256), Use: "sig"}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jwk}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk.Public()}})
	}))
	t.Cleanup(srv.Close)
	return &idp{signer: signer, url: srv.URL}
}

func (i *idp) token(t *testing.T, user string) string {
	t.Helper()
	claims, err := json.Marshal(map[string]any{
		"iss": i.url, "sub": user, "aud": "combine", "preferred_username": user,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := i.signer.Sign(claims)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// newConfigFor returns the settings of a module in a new folder, whose policy lets only
// user do anything.
func newConfigFor(t *testing.T, i *idp, user string) Config {
	t.Helper()
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.hujson")
	writePolicy(t, policy, user)
	return Config{
		DatabaseDSN: filepath.Join(dir, "combine.db"), DataDir: filepath.Join(dir, "data"),
		OIDCIssuer: i.url, OIDCJWKSURL: i.url, OIDCAudiences: []string{"combine"},
		PolicyFile: policy, LogOutput: testLog{t}, LogLevel: "warn",
	}
}

func writePolicy(t *testing.T, path, user string) {
	t.Helper()
	text := fmt.Sprintf(`{"combine": [{"principals": [%q], "capabilities": ["*"], "repo": "*"}]}`, user)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Logf("%s", bytes.TrimSpace(p))
	return len(p), nil
}

func start(t *testing.T, ctx context.Context, cfg Config) *Module { //nolint:revive // t comes first in helpers
	t.Helper()
	m, err := Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeModule(t, m) })
	return m
}

func closeModule(t *testing.T, m *Module) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := m.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func call(t *testing.T, h http.Handler, method, path, token, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func want(t *testing.T, h http.Handler, method, path, token, body string, code int) string {
	t.Helper()
	got, answer := call(t, h, method, path, token, body)
	if got != code {
		t.Fatalf("%s %s: %d %s, want %d", method, path, got, answer, code)
	}
	return answer
}

func repos(t *testing.T, h http.Handler, token string) []string {
	t.Helper()
	var list []struct{ Name string }
	answer := want(t, h, "GET", "/api/v1/repos", token, "", http.StatusOK)
	if err := json.Unmarshal([]byte(answer), &list); err != nil {
		t.Fatalf("%s: %v", answer, err)
	}
	names := make([]string, 0, len(list))
	for _, r := range list {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	return names
}

func wantRepos(t *testing.T, h http.Handler, token string, names ...string) {
	t.Helper()
	if got := repos(t, h, token); !slices.Equal(got, names) {
		t.Errorf("repositories %q, want %q", got, names)
	}
}

// waitForWorkers fails if goroutines of Combine go on.
func waitForWorkers(t *testing.T) {
	t.Helper()
	var left []string
	for range 100 {
		buf := make([]byte, 1<<20)
		left = nil
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "Combine/internal/") || strings.Contains(g, "robfig/cron") {
				left = append(left, g)
			}
		}
		if len(left) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("%d goroutines go on:\n%s", len(left), strings.Join(left, "\n\n"))
}

func TestEmbedStartServeAndClose(t *testing.T) {
	i := newIDP(t)
	cfg := newConfigFor(t, i, "alice")
	cfg.MTLSSANSuffix, cfg.AppStateEnabled = ".agents.example", true
	m := start(t, t.Context(), cfg)
	h, alice, bob := m.Handler(), i.token(t, "alice"), i.token(t, "bob")

	if m.Name() != "combine" || m.Prefix() != "/combine" {
		t.Errorf("name %q, prefix %q", m.Name(), m.Prefix())
	}
	want(t, h, "GET", "/v1/health", "", "", http.StatusOK)
	// 503 says that this build has no web UI, which needs a build tag.
	if code, body := call(t, h, "GET", "/ui/health", "", ""); code != http.StatusOK && code != http.StatusServiceUnavailable || !strings.Contains(body, `"combine"`) {
		t.Errorf("/ui/health: %d %s", code, body)
	}

	want(t, h, "GET", "/api/v1/repos", "", "", http.StatusUnauthorized)
	want(t, h, "POST", "/api/v1/repos", bob, `{"name":"app"}`, http.StatusForbidden)
	want(t, h, "POST", "/api/v1/repos", alice, `{"name":"app"}`, http.StatusCreated)
	wantRepos(t, h, alice, "app")
	want(t, h, "GET", "/combine/v1/app-state/user/slots", alice, "", http.StatusOK)

	mtls := m.MTLSHandler()
	if mtls == nil {
		t.Fatal("no handler for mTLS")
	}
	want(t, mtls, "GET", "/api/v1/user", "", "", http.StatusUnauthorized)
	want(t, mtls, "GET", "/api/v1/user", alice, "", http.StatusUnauthorized) // only certificates count
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/user", nil)
	cert := &x509.Certificate{DNSNames: []string{"builder.agents.example"}, NotAfter: time.Now().Add(time.Hour)}
	req.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}, VerifiedChains: [][]*x509.Certificate{{cert}}}
	rec := httptest.NewRecorder()
	mtls.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "builder") {
		t.Errorf("with a certificate: %d %s", rec.Code, rec.Body)
	}

	writePolicy(t, cfg.PolicyFile, "bob")
	if err := m.Reload(); err != nil {
		t.Fatal(err)
	}
	want(t, h, "POST", "/api/v1/repos", alice, `{"name":"more"}`, http.StatusForbidden)
	want(t, h, "POST", "/api/v1/repos", bob, `{"name":"more"}`, http.StatusCreated)

	closeModule(t, m)
	waitForWorkers(t)
}

// Pushes run the hooks, which check the policy, in processes of this program.
func TestEmbedPush(t *testing.T) {
	i := newIDP(t)
	cfg := newConfigFor(t, i, "alice")
	rules := `{"combine": [
		{"principals": ["alice"], "capabilities": ["*"], "repo": "*"},
		{"principals": ["bob"], "capabilities": ["repo:read", "repo:write"], "repo": "*", "branches": ["feat/*"]}]}`
	if err := os.WriteFile(cfg.PolicyFile, []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	m := start(t, t.Context(), cfg)
	srv := httptest.NewServer(m.Handler())
	defer func() { srv.Close() }()
	alice, bob := i.token(t, "alice"), i.token(t, "bob")
	want(t, m.Handler(), "POST", "/api/v1/repos", alice, `{"name":"app"}`, http.StatusCreated)

	work := t.TempDir()
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "one"}} {
		if out, err := git(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	push := func(token, ref string) (string, error) {
		return git("-c", "http.extraHeader=Authorization: Bearer "+token, "push", srv.URL+"/app", "HEAD:refs/heads/"+ref)
	}
	if out, err := push(alice, "main"); err != nil {
		t.Errorf("a push that the policy allows: %v\n%s", err, out)
	}
	if out, err := push(bob, "feat/x"); err != nil {
		t.Errorf("a push to an allowed branch: %v\n%s", err, out)
	}
	if out, err := push(bob, "other"); err == nil || !strings.Contains(out, "policy denied") {
		t.Errorf("a push that the policy forbids: %v\n%s", err, out)
	}

	// A host that can't run hooks.
	srv.Close()
	closeModule(t, m)
	hostRunsGitCommands.Store(false)
	defer hostRunsGitCommands.Store(true)
	cfg.LogOutput = io.Discard
	m = start(t, t.Context(), cfg)
	srv = httptest.NewServer(m.Handler())
	if out, err := push(alice, "unchecked"); err == nil {
		t.Errorf("a push without hooks got through:\n%s", out)
	}
}

func TestEmbedCancelAndRestart(t *testing.T) {
	i := newIDP(t)
	cfg := newConfigFor(t, i, "alice")
	cfg.AppStateEnabled = true
	alice := i.token(t, "alice")

	ctx, cancel := context.WithCancel(t.Context())
	m := start(t, ctx, cfg)
	want(t, m.Handler(), "POST", "/api/v1/repos", alice, `{"name":"kept"}`, http.StatusCreated)
	cancel()
	waitForWorkers(t)
	// Without time to wait, this only begins to close.
	_ = m.Close(ctx)
	closeModule(t, m)
	closeModule(t, m)

	m = start(t, t.Context(), cfg)
	want(t, m.Handler(), "GET", "/v1/health", "", "", http.StatusOK)
	wantRepos(t, m.Handler(), alice, "kept")

	// Callers at the same time get the same result.
	var calls sync.WaitGroup
	for range 4 {
		calls.Go(func() { closeModule(t, m) })
	}
	calls.Wait()
}

func TestEmbedTwoInstancesIsolated(t *testing.T) {
	i := newIDP(t)
	alice, bob := i.token(t, "alice"), i.token(t, "bob")
	cfgA, cfgB := newConfigFor(t, i, "alice"), newConfigFor(t, i, "bob")
	modules := make([]*Module, 2)
	var starts sync.WaitGroup
	for n, cfg := range []Config{cfgA, cfgB} {
		starts.Go(func() {
			m, err := Start(t.Context(), cfg)
			if err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(func() { closeModule(t, m) })
			modules[n] = m
		})
	}
	starts.Wait()
	if t.Failed() {
		t.FailNow()
	}
	a, b := modules[0], modules[1]

	want(t, a.Handler(), "POST", "/api/v1/repos", alice, `{"name":"of-a"}`, http.StatusCreated)
	want(t, b.Handler(), "POST", "/api/v1/repos", bob, `{"name":"of-b"}`, http.StatusCreated)
	want(t, a.Handler(), "POST", "/api/v1/repos", bob, `{"name":"x"}`, http.StatusForbidden)
	want(t, b.Handler(), "POST", "/api/v1/repos", alice, `{"name":"x"}`, http.StatusForbidden)
	wantRepos(t, a.Handler(), alice, "of-a")
	wantRepos(t, b.Handler(), bob, "of-b")

	closeModule(t, a)
	want(t, b.Handler(), "GET", "/v1/health", "", "", http.StatusOK)
	want(t, b.Handler(), "POST", "/api/v1/repos", bob, `{"name":"later"}`, http.StatusCreated)
	closeModule(t, b)
	waitForWorkers(t)
}

func TestEmbedNoGlobalSideEffects(t *testing.T) {
	flags := func() (names []string) {
		flag.CommandLine.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
		return names
	}
	before, logger, env := flags(), log.Default(), os.Environ()

	m := start(t, t.Context(), newConfigFor(t, newIDP(t), "alice"))
	closeModule(t, m)

	for _, path := range []string{"/", "/v1/health", "/ui/health", "/api/v1/repos", "/metrics", "/combine/"} {
		if _, pattern := http.DefaultServeMux.Handler(httptest.NewRequestWithContext(t.Context(), "GET", path, nil)); pattern != "" {
			t.Errorf("http.DefaultServeMux serves %s with %q", path, pattern)
		}
	}
	if after := flags(); !slices.Equal(before, after) {
		t.Errorf("flags changed from %q to %q", before, after)
	}
	if log.Default() != logger {
		t.Error("the default logger changed")
	}
	if !slices.Equal(env, os.Environ()) {
		t.Error("the environment changed")
	}
}

// A failed start leaves nothing running, and nothing in the way of the next one.
func TestEmbedFailedStart(t *testing.T) {
	good := newConfigFor(t, newIDP(t), "alice")
	for name, change := range map[string]func(*Config){
		"no data directory": func(c *Config) { c.DataDir = "" },
		"log level":         func(c *Config) { c.LogLevel = "loud" },
		"policy":            func(c *Config) { c.PolicyFile = "missing" },
		"OIDC":              func(c *Config) { c.OIDCIssuer = "" },
		"Hive, late":        func(c *Config) { c.HiveURL = "http://hive.example" },
		"webhook hosts":     func(c *Config) { c.WebhookInternalHosts = []string{"*"} },
		"bootstrap admins":  func(c *Config) { c.BootstrapAdmins = []string{"group:all"} },
		"credentials":       func(c *Config) { c.CredentialsKeyFile = "relative" },
	} {
		cfg := good
		change(&cfg)
		if m, err := Start(t.Context(), cfg); err == nil {
			closeModule(t, m)
			t.Errorf("%s: started", name)
		}
	}
	waitForWorkers(t)
	closeModule(t, start(t, t.Context(), good))
}
