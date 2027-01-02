package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/tests/testports"
)

// brokenGit starts to answer and then fails.
type brokenGit struct{ domain.GitServer }

const partialAnswer = "000eunpack ok\n"

func (brokenGit) Serve(_ context.Context, _ domain.GitService, _ string, call domain.GitCall) error {
	return failAfter(call, partialAnswer)
}

// failAfter copies output as the real server does, which sends it at once.
func failAfter(call domain.GitCall, output string) error {
	if _, err := io.Copy(call.Stdout, struct{ io.Reader }{strings.NewReader(output)}); err != nil {
		return err
	}
	return errors.New("signal: killed")
}

// gitHTTP is a server with the whole router and the repository "app".
type gitHTTP struct {
	*httptest.Server
	// url is that of the repository, with the credentials of its owner.
	url string
	// dir is the directory of the repository.
	dir string
	out bytes.Buffer
}

func newGitHTTP(t *testing.T, wrap func(domain.GitServer) domain.GitServer) *gitHTTP {
	t.Helper()
	st := openTestStore(t)
	dir := t.TempDir()
	ports := testports.New(dir)
	if wrap != nil {
		ports.Server = wrap(ports.Server)
	}
	be := backend.New(t.Context(), st, backend.BackendConfig{Ports: ports, GitRefFormat: domain.RefFormatFiles}, log.New(io.Discard))
	ada, err := st.UpsertIdentity(t.Context(), "id-ada", "ada", "Ada", domain.IdentityTypeUser)
	if err != nil {
		t.Fatal(err)
	}
	key, prefix, hash, err := domain.GenerateAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAPIKey(t.Context(), &domain.APIKey{IdentityID: ada.ID, Name: "k", KeyPrefix: prefix, KeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	if _, err := be.CreateRepository(t.Context(), "app", ada, domain.RepoOptions{}); err != nil {
		t.Fatal(err)
	}

	s := &gitHTTP{dir: filepath.Join(dir, "repos", "app.git")}
	// The installed hooks start the program that runs, which is this test.
	for _, hook := range []string{"pre-receive", "update", "post-receive", "post-update"} {
		s.setHook(t, hook, "exit 0")
	}
	cfg := config.DefaultConfig()
	cfg.DataPath = dir
	logger := log.New(&s.out)
	logger.SetFormatter(log.JSONFormatter)
	ctx := log.WithContext(config.WithContext(t.Context(), cfg), logger)
	ctx = backend.WithContext(domain.WithStoreContext(ctx, st), be)
	s.Server = httptest.NewServer(NewRouter(ctx, NewHTTPAuth(HTTPAuthOptions{Store: st})))
	t.Cleanup(s.Close)
	s.url = strings.Replace(s.URL, "://", "://x:"+key+"@", 1) + "/app.git"
	return s
}

func (s *gitHTTP) setHook(t *testing.T, name, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "hooks", name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil { //nolint:gosec
		t.Fatal(err)
	}
}

// results closes the server and returns the recorded results of an operation.
func (s *gitHTTP) results(t *testing.T, operation string) []string {
	t.Helper()
	s.Close()
	var results []string
	for line := range strings.Lines(s.out.String()) {
		var entry struct{ Msg, Operation, Result string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if entry.Msg == "repository access" && entry.Operation == operation {
			results = append(results, entry.Result)
		}
	}
	return results
}

// runGitClient runs a Git client, which must end soon.
func runGitClient(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "no_proxy=*")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("git %s hangs: %s", args[0], out)
	}
	return string(out), err
}

func mustGitClient(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := runGitClient(t, dir, args...); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newWork returns a working copy with two commits on main.
func newWork(t *testing.T) string {
	t.Helper()
	work := t.TempDir()
	mustGitClient(t, work, "init", "-q", "-b", "main")
	for _, m := range []string{"one", "two"} {
		mustGitClient(t, work, "commit", "-q", "--allow-empty", "-m", m)
	}
	return work
}

// A client must see that the response is incomplete if Git fails after the
// status was sent.
func TestGitRPCFailureAbortsResponse(t *testing.T) {
	for _, c := range []struct{ service, operation, encoding string }{
		{"git-receive-pack", "push", "identity"},
		{"git-receive-pack", "push", ""}, // the transport asks for gzip
		{"git-upload-pack", "fetch", "identity"},
	} {
		t.Run(c.service+" "+c.encoding, func(t *testing.T) {
			s := newGitHTTP(t, func(g domain.GitServer) domain.GitServer { return brokenGit{g} })
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			r, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url+"/"+c.service, strings.NewReader("0000"))
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("Content-Type", "application/x-"+c.service+"-request")
			if c.encoding != "" {
				r.Header.Set("Accept-Encoding", c.encoding)
			}
			resp, err := s.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close() //nolint:errcheck
			body, err := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK || string(body) != partialAnswer {
				t.Errorf("%d %q", resp.StatusCode, body)
			}
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Errorf("reading the response: %v, want %v", err, io.ErrUnexpectedEOF)
			}
			if got := s.results(t, c.operation); !slices.Equal(got, []string{"error"}) {
				t.Errorf("recorded %v", got)
			}
		})
	}
}

// failingPush lists refs as usual, but breaks each push.
type failingPush struct{ domain.GitServer }

func (f failingPush) Serve(ctx context.Context, service domain.GitService, repo string, call domain.GitCall) error {
	if call.AdvertiseRefs {
		return f.GitServer.Serve(ctx, service, repo, call)
	}
	// The start of a sideband packet that never ends.
	return failAfter(call, "0030\x01000eunpack ok\n")
}

func TestGitPushEndsWhenServerFails(t *testing.T) {
	s := newGitHTTP(t, func(g domain.GitServer) domain.GitServer { return failingPush{g} })
	if out, err := runGitClient(t, newWork(t), "push", s.url, "main"); err == nil {
		t.Errorf("the push succeeded: %s", out)
	}
	if got := s.results(t, "push"); !slices.Equal(got, []string{"error"}) {
		t.Errorf("recorded %v", got)
	}
}

// A refused push is a complete answer of Git.
func TestGitPushRefusedByHook(t *testing.T) {
	s := newGitHTTP(t, nil)
	s.setHook(t, "pre-receive", "echo 'main is frozen' >&2\nexit 1")
	out, err := runGitClient(t, newWork(t), "push", s.url, "main")
	if err == nil || !strings.Contains(out, "remote: main is frozen") || !strings.Contains(out, "[remote rejected] main -> main (pre-receive hook declined)") {
		t.Errorf("push: %v\n%s", err, out)
	}
	for _, broken := range []string{"RPC failed", "hung up", "disconnect"} {
		if strings.Contains(out, broken) {
			t.Errorf("the response was cut off: %s", out)
		}
	}
	if got := s.results(t, "push"); !slices.Equal(got, []string{"ok"}) {
		t.Errorf("recorded %v", got)
	}
}

// Requests that Git ends early, such as those of a shallow clone, are no failures.
func TestGitRPCCompletes(t *testing.T) {
	s := newGitHTTP(t, nil)
	work := newWork(t)
	mustGitClient(t, work, "push", "-q", s.url, "main")
	// Git first sends an empty request if the pack is larger than the buffer.
	mustGitClient(t, work, "commit", "-q", "--allow-empty", "-m", "three")
	mustGitClient(t, work, "-c", "http.postBuffer=100", "push", "-q", s.url, "main")
	for _, version := range []string{"0", "2"} {
		dir := filepath.Join(t.TempDir(), "clone")
		protocol := "protocol.version=" + version
		mustGitClient(t, work, "-c", protocol, "clone", "-q", "--depth=1", s.url, dir)
		mustGitClient(t, dir, "-c", protocol, "fetch", "-q", "--deepen=1")
		mustGitClient(t, dir, "-c", protocol, "fetch", "-q", "--unshallow")
		mustGitClient(t, work, "commit", "-q", "--allow-empty", "-m", "after "+version)
		mustGitClient(t, work, "push", "-q", s.url, "main")
		mustGitClient(t, dir, "-c", protocol, "pull", "-q")
	}
	for operation, atLeast := range map[string]int{"push": 5, "fetch": 8} {
		got := s.results(t, operation)
		if len(got) < atLeast || slices.ContainsFunc(got, func(r string) bool { return r != "ok" }) {
			t.Errorf("%s: recorded %v", operation, got)
		}
	}
}

func TestGitRPCRefusesBrokenGzip(t *testing.T) {
	s := newGitHTTP(t, nil)
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.url+"/git-upload-pack", strings.NewReader("no gzip at all"))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	r.Header.Set("Content-Encoding", "gzip")
	resp, err := s.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Errorf("%d, %v", resp.StatusCode, err)
	}
	if got := s.results(t, "fetch"); !slices.Equal(got, []string{"refused"}) {
		t.Errorf("recorded %v", got)
	}
}

func TestRecoverPanics(t *testing.T) {
	serve := func(value any) (code int, passed any) {
		defer func() { passed = recover() }()
		w := httptest.NewRecorder()
		h := recoverPanics(log.New(io.Discard), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(value) }))
		defer func() { code = w.Code }()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		return 0, nil
	}
	if _, passed := serve(http.ErrAbortHandler); passed != http.ErrAbortHandler {
		t.Errorf("abort: passed on %v", passed)
	}
	for _, value := range []any{"broken", fmt.Errorf("broken"), []int{1}} {
		if code, passed := serve(value); code != http.StatusInternalServerError || passed != nil {
			t.Errorf("%v: %d, passed on %v", value, code, passed)
		}
	}
}
