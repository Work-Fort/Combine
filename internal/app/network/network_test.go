package network

import (
	"bytes"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/internal/infra/upstreamhttp"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
		t.Setenv(k, "")
		t.Setenv(strings.ToUpper(k), "")
	}
}

func newService(t *testing.T, cfg Config) (*Service, *bytes.Buffer) {
	t.Helper()
	clearProxyEnv(t)
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var logs bytes.Buffer
	cfg.DataDir = t.TempDir()
	cfg.HTTP = upstreamhttp.Connector{}
	return New(st, cfg, log.New(&logs)), &logs
}

func testCert(t *testing.T) string {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
}

func TestSetValidates(t *testing.T) {
	s, logs := newService(t, Config{Managed: true})
	cert := testCert(t)
	ctx, actor := t.Context(), domain.SettingActor{ID: "id", Name: "alice", AuthMethod: "oidc"}

	const secret = "s3cret-value"
	for name, n := range map[string]domain.NetworkSettings{
		"no scheme":         {HTTPProxy: "u:" + secret + "@proxy:3128"},
		"socks":             {HTTPSProxy: "socks5://u:" + secret + "@proxy"},
		"no host":           {HTTPProxy: "http://u:" + secret + "@"},
		"port only":         {HTTPProxy: "http://u:" + secret + "@:3128"},
		"path":              {HTTPProxy: "http://u:" + secret + "@proxy/x"},
		"query":             {HTTPProxy: "http://u:" + secret + "@proxy?x"},
		"empty query":       {HTTPProxy: "http://u:" + secret + "@proxy?"},
		"fragment":          {HTTPProxy: "http://u:" + secret + "@proxy#"},
		"port":              {HTTPProxy: "http://u:" + secret + "@proxy:99999"},
		"empty port":        {HTTPProxy: "http://u:" + secret + "@proxy:"},
		"unparseable":       {HTTPProxy: "http://u:" + secret + "%zz@proxy"},
		"host characters":   {HTTPProxy: "http://u:" + secret + "@pro'xy"},
		"control character": {HTTPProxy: "http://u:" + secret + "\x01@proxy"},
		"escaped newline":   {HTTPProxy: "http://u:" + secret + "%0a@proxy"},
		"long proxy":        {HTTPProxy: "http://u:" + secret + "@" + strings.Repeat("a", MaxProxyURL)},
		"no_proxy newline":  {NoProxy: "a\n" + secret},
		"long no_proxy":     {NoProxy: strings.Repeat("a", MaxNoProxy+1)},
		"not PEM":           {CABundle: secret},
		"bad certificate":   {CABundle: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"},
		"bundle control":    {CABundle: cert + "\x00"},
		"long bundle":       {CABundle: cert + strings.Repeat("a", MaxCABundle)},
	} {
		err := s.Set(ctx, actor, n)
		if !errors.Is(err, domain.ErrInvalidSetting) || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.store.GetNetworkSettings(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("a refused change was saved: %v", err)
	}

	want := domain.NetworkSettings{
		HTTPProxy: "http://u:" + secret + "@proxy.corp.example:3128", HTTPSProxy: "https://[fd00::1]:8443",
		NoProxy: "corp.example, 10.0.0.0/8", CABundle: "# Corp\r\n" + strings.TrimSpace(cert),
	}
	if err := s.Set(ctx, actor, want); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx); err != nil || got != want {
		t.Errorf("settings = %+v, %v", got, err)
	}
	if err := s.Set(ctx, actor, domain.NetworkSettings{}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx); err != nil || got != (domain.NetworkSettings{}) {
		t.Errorf("not cleared: %+v, %v", got, err)
	}
	changes, err := s.store.ListNetworkSettingsChanges(ctx, 10)
	if err != nil || len(changes) != 2 || changes[0].Actor != actor || time.Since(changes[0].CreatedAt) > time.Minute {
		t.Errorf("changes = %+v, %v", changes, err)
	}
	if strings.Contains(logs.String(), secret) || !strings.Contains(logs.String(), "alice") {
		t.Errorf("logs = %s", logs)
	}
}

func TestProxyURL(t *testing.T) {
	s, _ := newService(t, Config{Managed: true, ServiceURLs: []string{"http://Pylon:18000/x", "", "ssh://combine.example:22"}})
	set := func(n domain.NetworkSettings) *Snapshot {
		t.Helper()
		if err := s.Set(t.Context(), domain.SettingActor{}, n); err != nil {
			t.Fatal(err)
		}
		return snapshot(t, s)
	}
	check := func(when string, snap *Snapshot, want map[string]string) {
		t.Helper()
		for raw, proxy := range want {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			got, err := snap.ProxyURL(u)
			if err != nil || (got == nil) != (proxy == "") || got != nil && got.Host != proxy || snap.Proxied(raw) != (proxy != "") {
				t.Errorf("%s: proxy for %s = %v, %v, want %q", when, raw, got, err, proxy)
			}
		}
	}

	t.Setenv("HTTPS_PROXY", "http://env:1")
	t.Setenv("NO_PROXY", "skip.example")
	unsaved := snapshot(t, s)
	check("never saved", unsaved, map[string]string{"https://github.com": "env:1", "https://skip.example": "", "http://github.com": ""})
	t.Setenv("ALL_PROXY", "http://all:1")
	check("all_proxy", snapshot(t, s), map[string]string{"https://github.com": "env:1", "http://github.com": "all:1"})

	saved := set(domain.NetworkSettings{HTTPProxy: "http://plain:1", HTTPSProxy: "http://tls:1", NoProxy: "ghe.example 10.0.0.0/8"})
	check("saved", saved, map[string]string{
		"https://github.com": "tls:1", "http://github.com": "plain:1", "https://skip.example": "tls:1",
		"https://ghe.example/x": "", "https://api.ghe.example": "", "https://10.1.2.3": "",
		"https://localhost": "", "https://127.0.0.1:8443": "", "https://[::1]": "", "https://LOCALHOST.": "",
		"https://host.docker.internal": "", "https://host.containers.internal": "",
		"https://pylon": "", "https://combine.example": "", "https://github.combine.example": "tls:1",
	})
	if saved.Proxied("git@github.com:a/b.git") || saved.Proxied("ssh://git@github.com/a/b") {
		t.Error("SSH goes through the proxy")
	}
	if saved.Key() == unsaved.Key() || saved.Key() != snapshot(t, s).Key() {
		t.Error("keys do not follow the settings")
	}

	// Cleared means no proxy, not the environment's.
	check("cleared", set(domain.NetworkSettings{}), map[string]string{"https://github.com": "", "http://github.com": ""})
	// A server that is no longer in local mode ignores what was saved.
	set(domain.NetworkSettings{HTTPSProxy: "http://tls:1"})
	s.cfg.Managed = false
	check("not local", snapshot(t, s), map[string]string{"https://github.com": "env:1"})

	// Like Go, ignore an invalid one, so the full address check applies.
	t.Setenv("HTTPS_PROXY", "http://u:p%zz@env:1")
	check("invalid in the environment", snapshot(t, s), map[string]string{"https://github.com": ""})
}

func snapshot(t *testing.T, s *Service) *Snapshot {
	t.Helper()
	snap, err := s.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestGitEnv(t *testing.T) {
	system, upstream, bundle := testCert(t), testCert(t)+"# upstream\n", testCert(t)
	systemFile, upstreamFile := filepath.Join(t.TempDir(), "roots.pem"), filepath.Join(t.TempDir(), "ca.pem")
	if err := errors.Join(os.WriteFile(systemFile, []byte("# system\n"+system), 0o600), os.WriteFile(upstreamFile, []byte(upstream), 0o600)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", systemFile)
	base := []string{"HOME=/x", "https_proxy=http://old", "HTTPS_PROXY=http://old", "http_proxy=old", "HTTP_PROXY=old", "ALL_PROXY=old", "all_proxy=old", "NO_PROXY=old", "no_proxy=old"}
	const github = "https://github.com/a/b"

	s, _ := newService(t, Config{Managed: true})
	env := func(rawURL string) []string {
		t.Helper()
		got, err := snapshot(t, s).GitEnv(base, rawURL)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := env(github); !slices.Equal(got, base) {
		t.Errorf("never saved: %v", got)
	}
	if err := s.Set(t.Context(), domain.SettingActor{}, domain.NetworkSettings{HTTPSProxy: "http://us%40er@proxy:1", NoProxy: "ghe.example"}); err != nil {
		t.Fatal(err)
	}
	if got := env(github); !slices.Equal(got, []string{"HOME=/x", "http_proxy=http://us%40er:@proxy:1", "https_proxy=http://us%40er:@proxy:1"}) {
		t.Errorf("proxied: %v", got)
	}
	if got := env("https://ghe.example/a"); !slices.Equal(got, []string{"HOME=/x"}) {
		t.Errorf("no_proxy: %v", got)
	}
	if got := env("git@github.com:a/b.git"); !slices.Equal(got, base) {
		t.Errorf("ssh: %v", got)
	}

	caFile := func() string {
		t.Helper()
		got := env(github)
		file, ok := strings.CutPrefix(got[len(got)-2], "GIT_SSL_CAINFO=")
		if !ok || got[len(got)-1] != "GIT_PROXY_SSL_CAINFO="+file {
			t.Fatalf("env = %v", got)
		}
		return file
	}
	content := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	// --upstream-ca-cert adds to the system's certificates, in any mode.
	s.cfg.CACertFile = upstreamFile
	s.cfg.Managed = false
	first := caFile()
	if got := content(first); !strings.Contains(got, system) || !strings.Contains(got, upstream) {
		t.Errorf("bundle = %s", got)
	}

	// Bad blocks would make OpenSSL refuse the file.
	s.cfg.Managed = true
	if err := s.Set(t.Context(), domain.SettingActor{}, domain.NetworkSettings{
		CABundle: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n" + bundle,
	}); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(filepath.Dir(first), "stale.pem")
	past := time.Now().Add(-2 * staleCAFile)
	if err := errors.Join(os.WriteFile(stale, nil, 0o600), os.Chtimes(stale, past, past)); err != nil {
		t.Fatal(err)
	}
	second := caFile()
	if got := content(second); !strings.Contains(got, system) || !strings.Contains(got, upstream) || !strings.Contains(got, bundle) || strings.Contains(got, "AAAA\n-----END") {
		t.Errorf("bundle = %s", got)
	}
	// A running git keeps its file, and a damaged one is replaced.
	if first == second || content(first) == "" {
		t.Error("the first file changed")
	}
	if err := os.WriteFile(second, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if caFile() != second || content(second) == "" {
		t.Error("the damaged file was not replaced")
	}
	if entries, err := os.ReadDir(filepath.Dir(first)); err != nil || len(entries) != 2 {
		t.Errorf("files = %v, %v, want the two in use", entries, err)
	}
}

func TestRedact(t *testing.T) {
	s, _ := newService(t, Config{Managed: true})
	if err := s.Set(t.Context(), domain.SettingActor{}, domain.NetworkSettings{
		HTTPProxy: "http://bob:p%40ss%2Fw0rd@a:1", HTTPSProxy: "http://al:xy@b:1",
	}); err != nil {
		t.Fatal(err)
	}
	snap := snapshot(t, s)
	got := snap.Redact("fatal: 'http://bob:p%40ss%2Fw0rd@a:1' p@ss/w0rd p%40ss%2Fw0rd Basic Ym9iOnBAc3MvdzByZA== http://al:xy@b:1 'http://al@b:1' Basic YWw6eHk= galaxy")
	for _, secret := range []string{"p@ss", "p%40ss", "Ym9i", "al:xy", "al@", "YWw6eHk"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q is left in %s", secret, got)
		}
	}
	if !strings.HasSuffix(got, "galaxy") {
		t.Errorf("garbled: %s", got)
	}

	clearProxyEnv(t)
	s.cfg.Managed = false
	if text := "ssh://git@host a:b"; snapshot(t, s).Redact(text) != text {
		t.Error("text changed without a proxy")
	}
	t.Setenv("https_proxy", "bob:hunter22@proxy:1")
	if got := snapshot(t, s).Redact("x hunter22"); got != "x [redacted]" {
		t.Errorf("environment: %s", got)
	}
}
