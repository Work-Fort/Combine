package publicgit_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/outbound"
	"github.com/Work-Fort/Combine/internal/infra/publicgit"
	"github.com/Work-Fort/Combine/internal/infra/sqlite"
	"github.com/Work-Fort/Combine/tests/gitsource"
	"github.com/Work-Fort/Combine/tests/testports"
)

var source = publicgit.Source{NewTransport: outbound.NewTransport}

func access(t *testing.T, srv *gitsource.Server, change func(*backend.BackendConfig)) domain.SourceAccess {
	t.Helper()
	st, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := backend.BackendConfig{
		Ports: testports.New(t.TempDir()), UpstreamAllowedHosts: []string{"127.0.0.1"}, UpstreamAllowPrivate: true, UpstreamCACert: srv.CAFile,
	}
	if change != nil {
		change(&cfg)
	}
	return backend.New(t.Context(), st, cfg, log.New(io.Discard)).PublicSourceAccess()
}

func staged(t *testing.T) domain.StagedRepo {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "staged.git")
	gitsource.Git(t, "", "init", "-q", "--bare", dir)
	return domain.StagedRepo(dir)
}

func TestFetch(t *testing.T) {
	// Everything that could give git a credential or make it run something.
	home := t.TempDir()
	for name, text := range map[string]string{
		".netrc":     "machine 127.0.0.1 login u password netrc-secret\n",
		".gitconfig": "[http]\n\textraHeader = Authorization: Bearer config-secret\n[credential]\n\thelper = \"!echo password=helper-secret; echo username=u; #\"\n",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("GIT_ASKPASS", "/bin/echo")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "http.extraHeader")
	t.Setenv("GIT_CONFIG_VALUE_0", "Authorization: Bearer env-secret")
	t.Setenv("GITHUB_TOKEN", "env-token")

	srv := gitsource.New(t)
	acc := access(t, srv, nil)
	found, err := source.Probe(t.Context(), acc, srv.URL+"/acme/app.git")
	if err != nil || found.URL != srv.URL+"/acme/app.git" || found.DefaultBranch != "trunk" {
		t.Fatalf("probe = %+v, %v", found, err)
	}
	to := staged(t)
	var bytes int64
	if err := source.Fetch(t.Context(), acc, found.URL, to, 1<<30, func(n int64) { bytes = n }); err != nil {
		t.Fatal(err)
	}
	refs := gitsource.Git(t, "", "--git-dir", string(to), "for-each-ref", "--format=%(refname)")
	if refs != "refs/heads/feature\nrefs/heads/trunk\nrefs/tags/v1" {
		t.Errorf("refs = %q", refs)
	}
	if bytes == 0 {
		t.Error("no progress")
	}
	if text := gitsource.Git(t, "", "--git-dir", string(to), "show", "trunk:big.bin"); !strings.Contains(text, "size 12345") {
		t.Errorf("the LFS pointer changed: %q", text)
	}
	for i, h := range srv.Headers() {
		if h.Get("Authorization") != "" || h.Get("Cookie") != "" {
			t.Errorf("%s had a credential", srv.Requests()[i])
		}
	}
	for _, r := range srv.Requests() {
		if strings.Contains(r, "elsewhere") || strings.Contains(r, "lfs") {
			t.Errorf("followed an address in the content: %s", r)
		}
	}
	if config, err := os.ReadFile(filepath.Join(string(to), "config")); err != nil || strings.Contains(string(config), srv.URL) {
		t.Errorf("config = %s, %v", config, err)
	}
}

func TestNotPublic(t *testing.T) {
	srv := gitsource.New(t)
	other := gitsource.New(t)
	acc := access(t, srv, nil)
	local := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	redirect := func(to string) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, r *http.Request) bool {
			http.Redirect(w, r, to, http.StatusFound)
			return true
		}
	}
	status := func(code int) func(http.ResponseWriter, *http.Request) bool {
		return func(w http.ResponseWriter, _ *http.Request) bool {
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(code)
			return true
		}
	}
	for name, handle := range map[string]func(http.ResponseWriter, *http.Request) bool{
		"sign in":                    status(401),
		"forbidden":                  status(403),
		"not found":                  status(404),
		"a page":                     func(w http.ResponseWriter, _ *http.Request) bool { _, _ = w.Write([]byte("<html>")); return true },
		"redirect to a sign-in page": redirect(srv.URL + "/login"),
		"redirect to another host":   redirect(local + "/acme/app.git/info/refs"),
		"redirect to HTTP":           redirect(strings.Replace(other.URL, "https", "http", 1) + "/acme/app.git/info/refs"),
		"redirect with a credential": redirect(strings.Replace(other.URL, "://", "://u:p@", 1) + "/acme/app.git/info/refs"),
		"redirects without an end":   redirect(srv.URL + "/acme/app.git/info/refs"),
	} {
		t.Run(name, func(t *testing.T) {
			srv.Handle(handle)
			if _, err := source.Probe(t.Context(), acc, srv.URL+"/acme/app.git"); !errors.Is(err, domain.ErrSourceNotPublic) {
				t.Errorf("probe = %v", err)
			}
			if name == "a page" {
				return
			}
			// Git follows no redirect at all.
			if err := source.Fetch(t.Context(), acc, srv.URL+"/acme/app.git", staged(t), 1<<30, func(int64) {}); err == nil {
				t.Error("fetched")
			}
		})
	}
	if got := other.Requests(); len(got) != 0 {
		t.Errorf("requests to the other server: %v", got)
	}
	for _, h := range srv.Headers() {
		if h.Get("Authorization") != "" {
			t.Error("a request had a credential")
		}
	}

	t.Run("private address", func(t *testing.T) {
		srv.Handle(nil)
		before := len(srv.Requests())
		acc := access(t, srv, func(c *backend.BackendConfig) { c.UpstreamAllowPrivate = false })
		if _, err := source.Probe(t.Context(), acc, srv.URL+"/acme/app.git"); !errors.Is(err, domain.ErrSourceNotPublic) {
			t.Errorf("probe = %v", err)
		}
		if err := source.Fetch(t.Context(), acc, srv.URL+"/acme/app.git", staged(t), 1<<30, func(int64) {}); !errors.Is(err, domain.ErrSourceNotPublic) {
			t.Errorf("fetch = %v", err)
		}
		if len(srv.Requests()) != before {
			t.Error("the server was asked")
		}
	})
}

func TestRedirectToAnotherRepository(t *testing.T) {
	srv := gitsource.New(t)
	srv.Handle(func(w http.ResponseWriter, r *http.Request) bool {
		rest, old := strings.CutPrefix(r.URL.Path, "/old/name")
		if old {
			http.Redirect(w, r, srv.URL+"/acme/app.git"+rest+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
		}
		return old
	})
	found, err := source.Probe(t.Context(), access(t, srv, nil), srv.URL+"/old/name")
	if err != nil || found.URL != srv.URL+"/acme/app.git" {
		t.Errorf("probe = %+v, %v", found, err)
	}
}

func TestFetchStops(t *testing.T) {
	srv := gitsource.New(t)
	acc := access(t, srv, nil)
	if err := source.Fetch(t.Context(), acc, srv.URL+"/acme/app.git", staged(t), 100, func(int64) {}); !errors.Is(err, domain.ErrSourceTooLarge) {
		t.Errorf("over the limit: %v", err)
	}
	held := make(chan struct{})
	srv.Handle(func(_ http.ResponseWriter, r *http.Request) bool {
		<-r.Context().Done()
		close(held)
		return true
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := source.Fetch(ctx, acc, srv.URL+"/acme/app.git", staged(t), 1<<30, func(int64) {}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("after a timeout: %v in %s", err, time.Since(start))
	}
	select {
	case <-held: // git is gone
	case <-time.After(5 * time.Second):
		t.Error("git still runs")
	}
}
