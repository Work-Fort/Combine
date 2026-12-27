// Package gitsource is an HTTPS Git server for tests of what reads the repositories
// of others.
package gitsource

import (
	"encoding/pem"
	"net/http"
	"net/http/cgi" //nolint:gosec // a test server
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Server serves every repository below Dir to everybody.
type Server struct {
	*httptest.Server
	// Dir has acme/app.git, and CAFile the certificate to trust.
	Dir, CAFile string

	mu       sync.Mutex
	handle   func(http.ResponseWriter, *http.Request) bool
	requests []string
	headers  []http.Header
}

// New starts a server with acme/app.git. Its default branch is trunk, and it has the
// branch feature, the tag v1, a ref that is neither, a submodule and an LFS pointer.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{Dir: t.TempDir()}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + s.Dir, "GIT_HTTP_EXPORT_ALL=1"}}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests, s.headers = append(s.requests, r.Method+" "+r.URL.Path), append(s.headers, r.Header.Clone())
		handle := s.handle
		s.mu.Unlock()
		if handle == nil || !handle(w, r) {
			backend.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(s.Close)
	s.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(s.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	s.Add(t, "acme/app.git", "hello\n")
	return s
}

// Add makes a repository whose README has this content.
func (s *Server) Add(t testing.TB, name, readme string) {
	t.Helper()
	dir := filepath.Join(s.Dir, name)
	Git(t, "", "init", "-q", "--bare", "-b", "trunk", dir)
	data := func(text string) string { return "data " + strconv.Itoa(len(text)) + "\n" + text + "\n" }
	stream := "commit refs/heads/trunk\nmark :1\ncommitter T <t@example.test> 1700000000 +0000\n" + data("first") +
		"M 100644 inline README.md\n" + data(readme) +
		"M 100644 inline .gitattributes\n" + data("*.bin filter=lfs\n") +
		"M 100644 inline .lfsconfig\n" + data("[lfs]\n\turl = "+s.URL+"/lfs-elsewhere\n") +
		"M 100644 inline big.bin\n" + data("version https://git-lfs.github.com/spec/v1\noid sha256:"+strings.Repeat("ab", 32)+"\nsize 12345\n") +
		"M 100644 inline .gitmodules\n" + data("[submodule \"sub\"]\n\tpath = sub\n\turl = "+s.URL+"/submodule-elsewhere\n") +
		"M 160000 " + strings.Repeat("12", 20) + " sub\n" +
		"reset refs/heads/feature\nfrom :1\n\nreset refs/tags/v1\nfrom :1\n\nreset refs/pull/1/head\nfrom :1\n\n"
	Git(t, stream, "--git-dir", dir, "fast-import", "--quiet")
}

// Git runs git and returns what it prints.
func Git(t testing.TB, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Handle lets handle answer requests. If it returns false, the server answers.
func (s *Server) Handle(handle func(http.ResponseWriter, *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handle = handle
}

// Requests returns the requests so far.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Headers returns the headers of the requests so far.
func (s *Server) Headers() []http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]http.Header(nil), s.headers...)
}
