package backend

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/log/v2"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/tests/testports"
	"github.com/Work-Fort/Combine/tests/teststore"
)

// fakeDNS makes this process resolve only the given names.
func fakeDNS(t *testing.T, hosts map[string]string) {
	t.Helper()
	pc, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) != 1 {
				continue
			}
			m.Response, m.Additionals = true, nil
			q := m.Questions[0]
			ip, ok := hosts[strings.TrimSuffix(q.Name.String(), ".")]
			if !ok {
				m.RCode = dnsmessage.RCodeNameError
			} else if q.Type == dnsmessage.TypeA {
				m.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, Type: q.Type},
					Body:   &dnsmessage.AResource{A: [4]byte(net.ParseIP(ip).To4())},
				}}
			}
			if out, err := m.Pack(); err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	old := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", pc.LocalAddr().String())
	}}
	t.Cleanup(func() {
		net.DefaultResolver = old
		_ = pc.Close()
	})
}

const (
	proxyUser = "bob"
	proxyPass = "p@ss/hunter2"
)

// connectProxy is an HTTP proxy with credentials on a private address. It
// tunnels every request for example.com to one server and refuses the rest.
type connectProxy struct {
	url string

	mu      sync.Mutex
	targets []string
}

func (p *connectProxy) seen() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.targets, " ")
}

func startConnectProxy(t *testing.T, server string) *connectProxy {
	t.Helper()
	p := &connectProxy{}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(proxyUser+":"+proxyPass))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != want {
			w.Header().Set("Proxy-Authenticate", `Basic realm="proxy"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		p.mu.Lock()
		p.targets = append(p.targets, r.Host)
		p.mu.Unlock()
		if r.Method != http.MethodConnect || r.Host != "example.com:443" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		up, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", server)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer up.Close()
		down, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer down.Close()
		_, _ = io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, down); _ = up.Close() }()
		_, _ = io.Copy(down, up)
	}))
	t.Cleanup(srv.Close)
	p.url = "http://" + proxyUser + ":p%40ss%2Fhunter2@" + srv.Listener.Addr().String()
	return p
}

func certPEM(srv *httptest.Server) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

// networkEnv is a backend in local mode that must not connect to private
// addresses, and example.com behind a proxy. example.com does not resolve.
type networkEnv struct {
	t    *testing.T
	be   *Backend
	logs *bytes.Buffer
}

func newNetworkEnv(t *testing.T, apiURL string) *networkEnv {
	t.Helper()
	for _, k := range []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(k, "")
		t.Setenv(strings.ToUpper(k), "")
	}
	t.Setenv("COMBINE_UPSTREAM_TOKEN", "")
	fakeDNS(t, map[string]string{"private.example": "10.9.9.9", "github.com": "192.0.2.1"})
	st := teststore.Open(t)
	dir := t.TempDir()
	var logs bytes.Buffer
	be := New(t.Context(), st, BackendConfig{
		Ports: testports.New(dir), GitRefFormat: domain.RefFormatFiles, LocalMode: true,
		UpstreamAllowedHosts: []string{"github.com", "example.com", "private.example", "10.9.9.9", "localhost"},
		ForgeAdapters:        githubAdapter(apiURL),
	}, log.NewWithOptions(&logs, log.Options{Level: log.DebugLevel}))
	return &networkEnv{t: t, be: be, logs: &logs}
}

func (e *networkEnv) set(n domain.NetworkSettings) {
	e.t.Helper()
	if err := e.be.network.Set(e.t.Context(), domain.SettingActor{Name: "admin"}, n); err != nil {
		e.t.Fatal(err)
	}
}

// checkSecret fails if text has the proxy's password in any form.
func checkSecret(t *testing.T, where, text string) {
	t.Helper()
	for _, s := range []string{proxyPass, "p%40ss", "hunter2", base64.StdEncoding.EncodeToString([]byte(proxyUser + ":" + proxyPass))} {
		if strings.Contains(text, s) {
			t.Errorf("%s has the proxy password: %s", where, text)
		}
	}
}

func seedUpstream(t *testing.T) (bare, work string) {
	t.Helper()
	dir := t.TempDir()
	bare, work = filepath.Join(dir, "upstream.git"), filepath.Join(dir, "work")
	runTestGit(t, dir, "init", "--bare", "-b", "main", bare)
	runTestGit(t, bare, "config", "http.receivepack", "true")
	runTestGit(t, dir, "init", "-b", "main", work)
	runTestGit(t, work, "commit", "--allow-empty", "-m", "one")
	runTestGit(t, work, "push", bare, "main")
	return bare, work
}

// gitHandler serves bare as /upstream.git. before runs ahead of each request and
// may answer it.
func gitHandler(t *testing.T, bare string, before func(http.ResponseWriter, *http.Request) bool) *httptest.Server {
	t.Helper()
	repoURL, _, _ := startTLSGitUpstream(t, bare, func() string { return "" })
	backend := strings.TrimSuffix(strings.TrimPrefix(repoURL, "https://"), "/upstream.git")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if before != nil && before(w, r) {
			return
		}
		r2 := r.Clone(r.Context())
		r2.RequestURI, r2.URL.Scheme, r2.URL.Host = "", "https", backend
		resp, err := httptestClient.Do(r2)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// httptestClient trusts the certificate that all httptest servers share.
var httptestClient = func() *http.Client {
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	return srv.Client()
}()

const exampleRepo = "https://example.com/upstream.git"

func TestGitThroughProxy(t *testing.T) {
	bare, work := seedUpstream(t)
	var hook atomic.Pointer[func()]
	srv := gitHandler(t, bare, func(http.ResponseWriter, *http.Request) bool {
		if fn := hook.Swap(nil); fn != nil {
			(*fn)()
		}
		return false
	})
	proxy := startConnectProxy(t, srv.Listener.Addr().String())
	e := newNetworkEnv(t, "")
	ctx := t.Context()
	good := domain.NetworkSettings{HTTPSProxy: proxy.url, CABundle: certPEM(srv)}
	imp := func(name string) error {
		_, _, err := e.be.ImportUpstreamRepository(ctx, name, nil, ImportUpstreamRequest{UpstreamURL: exampleRepo})
		return err
	}

	if err := imp("app"); err == nil || proxy.seen() != "" {
		t.Fatalf("import without settings = %v, proxy saw %q", err, proxy.seen())
	}
	// An old proxy in the environment loses to the saved one.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
	e.set(good)
	if err := imp("app"); err != nil {
		t.Fatalf("import: %v", err)
	}

	// A running sync keeps the settings it started with; the next has the new.
	wrong := good
	wrong.HTTPSProxy = strings.Replace(proxy.url, "p%40ss", "wr%40ng", 1)
	runTestGit(t, work, "commit", "--allow-empty", "-m", "two")
	runTestGit(t, work, "push", bare, "main")
	change := func() { e.set(wrong) }
	hook.Store(&change)
	if res, err := e.be.SyncUpstream(ctx, "app", SyncOptions{}); err != nil || res.Branches[0].Action != "fast_forwarded" {
		t.Fatalf("sync during a change = %+v, %v", res, err)
	}
	if hook.Load() != nil {
		t.Fatal("the settings did not change during the sync")
	}
	_, err := e.be.SyncUpstream(ctx, "app", SyncOptions{})
	if err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("sync with a wrong password = %v", err)
	}
	if strings.Contains(err.Error(), "wr@ng") || strings.Contains(err.Error(), "wr%40ng") {
		t.Errorf("the error has the password: %v", err)
	}

	// Not even verbose output leaks. Git doesn't get these settings from the environment
	// of the server, so a program before it in PATH sets them.
	e.set(good)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	verbose := "#!/bin/sh\nexport GIT_CURL_VERBOSE=1 GIT_TRACE_REDACT=0\nexec '" + git + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(verbose), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo, err := e.be.OpenRepo("app")
	if err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoDir(repo), "branch", "feat/x", "main")
	if _, err := e.be.PublishBranch(ctx, "app", PublishBranchOptions{Branch: "feat/x"}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	refuse := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(refuse, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
	runTestGit(t, repoDir(repo), "branch", "feat/y", "main")
	_, err = e.be.PublishBranch(ctx, "app", PublishBranchOptions{Branch: "feat/y"})
	if err == nil || !strings.Contains(err.Error(), "CONNECT example.com") {
		t.Fatalf("refused publish = %v, want verbose output", err)
	}
	checkSecret(t, "publish error", err.Error())

	e.set(domain.NetworkSettings{})
	if _, err := e.be.SyncUpstream(ctx, "app", SyncOptions{}); err == nil || !strings.Contains(err.Error(), "resolve upstream host") {
		t.Errorf("sync after clearing = %v", err)
	}
	checkSecret(t, "log", e.logs.String())
}

func TestMirrorThroughProxy(t *testing.T) {
	bare, work := seedUpstream(t)
	srv := gitHandler(t, bare, nil)
	proxy := startConnectProxy(t, srv.Listener.Addr().String())
	e := newNetworkEnv(t, "")
	e.set(domain.NetworkSettings{HTTPSProxy: proxy.url, CABundle: certPEM(srv)})
	ctx := t.Context()

	snap, err := e.be.network.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := repoPath(e.be, "mirror")
	if err := e.be.cfg.Ports.Remote.Clone(ctx, snap, exampleRepo, "mirror", true); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, work, "commit", "--allow-empty", "-m", "two")
	runTestGit(t, work, "push", bare, "main")
	if err := e.be.UpdateMirror(ctx, snap, "mirror"); err != nil {
		t.Fatal(err)
	}
	if got, want := runTestGit(t, path, "rev-parse", "main"), runTestGit(t, work, "rev-parse", "main"); got != want {
		t.Errorf("mirror is at %s, want %s", got, want)
	}

	// LFS objects of mirrors come the same way.
	client, err := outbound.HTTPClient(snap)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, exampleRepo+"/info/refs?service=git-upload-pack", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %s", resp.Status)
	}
}

// A redirect must not make git connect directly to an address that was never
// checked, not even to one that no_proxy lists.
func TestGitRedirectStaysOnProxy(t *testing.T) {
	var direct atomic.Int32
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		direct.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer internal.Close()
	internalTLS := httptest.NewTLSServer(internal.Config.Handler)
	defer internalTLS.Close()

	var target atomic.Value
	srv := gitHandler(t, "unused", func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, target.Load().(string)+r.URL.RequestURI(), http.StatusFound)
		return true
	})
	proxy := startConnectProxy(t, srv.Listener.Addr().String())
	e := newNetworkEnv(t, "")
	e.set(domain.NetworkSettings{HTTPSProxy: proxy.url, NoProxy: "127.0.0.0/8", CABundle: certPEM(srv)})

	for _, to := range []string{internal.URL, internalTLS.URL} {
		target.Store(to)
		_, _, err := e.be.ImportUpstreamRepository(t.Context(), "app", nil, ImportUpstreamRequest{UpstreamURL: exampleRepo})
		if err == nil || direct.Load() != 0 {
			t.Errorf("redirect to %s: %v, %d direct requests", to, err, direct.Load())
		}
		if _, host, _ := strings.Cut(to, "://"); !strings.Contains(proxy.seen(), host) {
			t.Errorf("the redirect to %s did not reach the proxy: %s", to, proxy.seen())
		}
	}
}

func TestUpstreamAddressChecks(t *testing.T) {
	e := newNetworkEnv(t, "")
	for _, tc := range []struct {
		name, url, noProxy string
		proxied, ok        bool
	}{
		{"unresolvable", "https://example.com/r", "", false, false},
		{"unresolvable through the proxy", "https://example.com/r", "", true, true},
		{"unresolvable in no_proxy", "https://example.com/r", "example.com", true, false},
		{"public in no_proxy", "https://github.com/r", "github.com", true, true},
		{"resolves to private", "https://private.example/r", "", false, false},
		{"resolves to private through the proxy", "https://private.example/r", "", true, false},
		{"resolves to private in no_proxy", "https://private.example/r", "private.example", true, false},
		{"private literal through the proxy", "https://10.9.9.9/r", "", true, false},
		{"localhost", "https://localhost/r", "", true, false},
		{"host that is not allowed", "https://other.example/r", "", true, false},
		{"SSH ignores the proxy", "git@example.com:a/b.git", "", true, false},
	} {
		n := domain.NetworkSettings{NoProxy: tc.noProxy}
		if tc.proxied {
			n.HTTPProxy, n.HTTPSProxy = "http://127.0.0.1:1", "http://127.0.0.1:1"
		}
		e.set(n)
		if _, err := e.be.connectUpstream(t.Context(), tc.url); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestPollerThroughProxy(t *testing.T) {
	var redirect atomic.Value
	redirect.Store("")
	var conns atomic.Int32
	closed := make(chan struct{}, 10)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to := redirect.Load().(string); to != "" {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "yes"})
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			conns.Add(1)
		case http.StateClosed:
			closed <- struct{}{}
		}
	}
	srv.StartTLS()
	defer srv.Close()
	proxy := startConnectProxy(t, srv.Listener.Addr().String())

	newClient := func(apiURL string) (*networkEnv, func() error) {
		t.Helper()
		e := newNetworkEnv(t, apiURL)
		if _, err := e.be.NewUpstreamPoller(); err != nil {
			t.Fatal(err)
		}
		// The connections the poller's adapter gets.
		client, err := github.New(github.Config{BaseURL: apiURL, Transport: outbound.NewTransport(e.be.forgeEnv())})
		if err != nil {
			t.Fatal(err)
		}
		return e, func() error {
			var out map[string]string
			_, err := client.Get(t.Context(), github.Request{Path: "/x"}, &out)
			if err == nil && out["ok"] != "yes" {
				t.Errorf("response = %v", out)
			}
			return err
		}
	}

	e, get := newClient("https://example.com")
	good := domain.NetworkSettings{HTTPSProxy: proxy.url, CABundle: certPEM(srv)}
	if err := get(); err == nil {
		t.Error("example.com is reachable without the proxy")
	}
	e.set(good)
	for range 3 {
		if err := get(); err != nil {
			t.Fatal(err)
		}
	}
	if conns.Load() != 1 {
		t.Errorf("%d connections for unchanged settings, want 1", conns.Load())
	}
	redirect.Store("https://10.9.9.9/x")
	if err := get(); err == nil || !strings.Contains(err.Error(), github.ErrCrossHostRedirect.Error()) {
		t.Errorf("redirect = %v", err)
	}
	redirect.Store("")

	// The next request switches and closes the idle connection.
	wrong := good
	wrong.HTTPSProxy = strings.Replace(proxy.url, "p%40ss", "wr%40ng", 1)
	e.set(wrong)
	if err := get(); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("wrong password = %v", err)
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("the old connection stays open")
	}
	e.set(domain.NetworkSettings{CABundle: good.CABundle})
	if err := get(); err == nil {
		t.Error("still works after clearing the proxy")
	}
	// Never saved, the poller follows the environment. It does not trust the
	// server there, so reaching it fails on the certificate.
	_, get = newClient("https://example.com")
	t.Setenv("HTTPS_PROXY", proxy.url)
	if err := get(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("environment proxy = %v, want a certificate error", err)
	}

	// Private API hosts stay blocked on every path.
	for _, tc := range []struct {
		name, url, want string
		n               domain.NetworkSettings
	}{
		{"direct", "https://private.example", "blocked connection", domain.NetworkSettings{}},
		{"no_proxy", "https://private.example", "blocked connection", domain.NetworkSettings{HTTPSProxy: proxy.url, NoProxy: "private.example"}},
		{"no_proxy address", "https://10.9.9.9", "blocked connection", domain.NetworkSettings{HTTPSProxy: proxy.url, NoProxy: "10.0.0.0/8"}},
		{"proxied", "https://private.example", "blocked address", domain.NetworkSettings{HTTPSProxy: proxy.url}},
		{"proxied address", "https://10.9.9.9", "is blocked", domain.NetworkSettings{HTTPSProxy: proxy.url}},
	} {
		before := proxy.seen()
		e, get := newClient(tc.url)
		e.set(tc.n)
		err := get()
		if err == nil || !strings.Contains(err.Error(), tc.want) || proxy.seen() != before {
			t.Errorf("%s = %v, want %q", tc.name, err, tc.want)
		}
		if err != nil {
			checkSecret(t, tc.name, err.Error())
		}
	}
}
