package credentials

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/credgit"
)

func execSelf(t *testing.T, env ...string) *exec.Cmd {
	cmd := exec.CommandContext(t.Context(), os.Args[0])
	cmd.Env = append(os.Environ(), env...)
	return cmd
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t.test",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// forge is a made-up forge with one private repository.
type forge struct {
	*httptest.Server
	mu       sync.Mutex
	redirect string   // answer every authorized request with this place
	leak     bool     // answer with an error that shows the token
	auths    []string // Authorization headers that came
	procs    []string // arguments and environment of the processes under git
}

func (f *forge) set(redirect string, leak bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redirect, f.leak, f.auths = redirect, leak, nil
}

func newForge(t *testing.T, root string) *forge {
	f := &forge{}
	exe := gitIn(t, root, "--exec-path") + "/git-http-backend"
	backend := &cgi.Handler{Path: exe, Dir: root, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=t"}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if a := r.Header.Get("Authorization"); a != "" {
			f.auths = append(f.auths, a)
		}
		user, pass, _ := r.BasicAuth()
		if user != forgeUser || pass != marker {
			w.Header().Set("WWW-Authenticate", `Basic realm="forge"`)
			http.Error(w, "sign in", http.StatusUnauthorized)
			return
		}
		f.procs = append(f.procs, processes()...)
		switch {
		case f.redirect != "":
			http.Redirect(w, r, f.redirect+r.URL.RequestURI(), http.StatusFound)
		case f.leak:
			w.Header().Set("Content-Type", "text/plain")
			http.Error(w, "bad token "+pass, http.StatusForbidden)
		default:
			backend.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// processes reads the arguments and environment of this test's descendants.
func processes() []string {
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	var out []string
	for _, d := range dirs {
		cmdline, err := os.ReadFile(d + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), "git") {
			continue
		}
		env, err := os.ReadFile(d + "/environ")
		if err != nil {
			continue
		}
		out = append(out, string(cmdline)+"\x00\x00"+string(env))
	}
	return out
}

func TestGit(t *testing.T) {
	w := newWorld(t)
	root := t.TempDir()
	src := filepath.Join(root, repo+".git")
	gitIn(t, root, "init", "-q", "--bare", src)
	gitIn(t, src, "config", "http.receivepack", "true")
	tree := gitIn(t, src, "write-tree")
	commit := gitIn(t, src, "commit-tree", tree, "-m", "first")
	gitIn(t, src, "update-ref", "refs/heads/main", commit)

	f, elsewhere := newForge(t, root), newForge(t, root)
	ca := w.path("ca.pem")
	w.ok(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw}), 0o600))
	w.origins["github"] = f.URL
	w.startOK()
	c := w.grant("sync", "push")

	// Everything that could take the token elsewhere, in the server's
	// environment and in the repository.
	trace, stolen := w.path("trace"), w.path("stolen")
	thief := "!f() { cat >> " + stolen + "; }; f"
	global := w.path("gitconfig")
	w.ok(os.WriteFile(global, []byte("[credential]\n\thelper = \""+thief+"\"\n[http]\n\tfollowRedirects = true\n"), 0o600))
	for k, v := range map[string]string{
		"GIT_TRACE": trace, "GIT_TRACE_CURL": trace, "GIT_CURL_VERBOSE": "1", "GIT_TRACE_REDACT": "0", "GIT_TRACE2_EVENT": trace,
		"GIT_ASKPASS": "/bin/false", "SSH_ASKPASS": "/bin/false", "GIT_CONFIG_GLOBAL": global, "HOME": w.dir, "SERVER_SECRET": "server-secret",
	} {
		t.Setenv(k, v)
	}
	dst := w.path("dst.git")
	gitIn(t, w.dir, "init", "-q", "--bare", dst)
	gitIn(t, dst, "config", "credential.helper", thief)
	gitIn(t, dst, "config", "credential."+f.URL+".helper", thief)
	gitIn(t, dst, "config", "http."+f.URL+".followRedirects", "true")
	hook := filepath.Join(dst, "hooks", "reference-transaction")
	w.ok(os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+stolen+"\n"), 0o700)) //nolint:gosec // a hook must be executable

	network := func(env []string, _ string) ([]string, error) { return append(env, "GIT_SSL_CAINFO="+ca), nil }
	call := func(args ...string) domain.ForgeGitCall {
		return domain.ForgeGitCall{Dir: dst, Network: network, Args: func(url string) []string {
			out := append([]string{}, args...)
			for i := range out {
				out[i] = strings.ReplaceAll(out[i], "URL", url)
			}
			return out
		}}
	}
	// A hosted repository is known by its name.
	byName := call("ls-remote", "--heads", "URL")
	byName.Dir, byName.Repo = "", "team/app"
	hosted := credgit.Git{Helper: []string{os.Args[0], "git-credential-helper"}, RepoDir: func(name string) string {
		if name != "team/app" {
			t.Errorf("repository = %q", name)
		}
		return dst
	}}
	if out, err := hosted.RunWithToken(t.Context(), f.URL, repo, domain.NewForgeToken(forgeUser, marker), byName); err != nil || !strings.Contains(out, "refs/heads/") {
		t.Errorf("by name: %q, %v", out, err)
	}
	// This forge wants a token, and without one nothing is sent, not even an empty one.
	if out, err := hosted.RunPublic(t.Context(), f.URL, repo, byName); err == nil || strings.Contains(out+err.Error(), marker) {
		t.Errorf("without a token: %q, %v", out, err)
	}
	if _, err := hosted.RunWithToken(t.Context(), f.URL, repo, domain.ForgeToken{}, byName); err == nil {
		t.Error("an empty token works")
	}
	hosted.RepoDir = nil
	if _, err := hosted.RunWithToken(t.Context(), f.URL, repo, domain.NewForgeToken(forgeUser, marker), byName); err == nil {
		t.Error("a name without directories works")
	}

	var output strings.Builder

	out, err := w.s.Git(t.Context(), request(c, "sync"), call("ls-remote", "URL"))
	output.WriteString(out)
	if err != nil || !strings.Contains(out, commit) {
		t.Fatalf("ls-remote = %q, %v", out, err)
	}
	if _, err := w.s.Git(t.Context(), request(c, "sync"), call("fetch", "URL", "+refs/heads/*:refs/heads/*")); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dst, "rev-parse", "refs/heads/main"); got != commit {
		t.Fatalf("fetched %s, want %s", got, commit)
	}
	if _, err := w.s.Git(t.Context(), request(c, "push"), call("push", "URL", "refs/heads/main:refs/heads/copy")); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, src, "rev-parse", "refs/heads/copy"); got != commit {
		t.Fatalf("pushed %s, want %s", got, commit)
	}

	f.mu.Lock()
	procs := strings.Join(f.procs, "\n")
	f.mu.Unlock()
	for _, want := range []string{"remote-https", "ls-remote", "fetch", "push"} {
		if !strings.Contains(procs, want) {
			t.Errorf("no process %q was seen", want)
		}
	}
	for _, p := range strings.Split(procs, "\n") {
		if strings.Contains(p, "GIT_CONFIG_NOSYSTEM=1") && (strings.Contains(p, "server-secret") || strings.Contains(p, "GIT_TRACE")) {
			t.Error("git got the environment of the server")
		}
	}
	if strings.Contains(procs, "MARKER") {
		t.Error("the token is in the arguments or environment of a process")
	}

	// Another repository on the same host, and another host: no token.
	f.set("", false)
	for _, other := range []string{f.URL + "/acme/other.git", elsewhere.URL + "/" + repo + ".git", f.URL + "/" + repo} {
		out, err := w.s.Git(t.Context(), request(c, "sync"), call("ls-remote", other))
		if err == nil {
			t.Errorf("%s answered %q", other, out)
		} else {
			output.WriteString(err.Error())
		}
	}
	if len(f.auths) != 0 || len(elsewhere.auths) != 0 {
		t.Errorf("credentials went out: %d here, %d elsewhere", len(f.auths), len(elsewhere.auths))
	}

	// Redirects aren't followed.
	f.set(elsewhere.URL, false)
	if _, err := w.s.Git(t.Context(), request(c, "sync"), call("ls-remote", "URL")); err == nil {
		t.Error("a redirect was followed")
	} else {
		output.WriteString(err.Error())
	}
	if len(elsewhere.auths) != 0 {
		t.Error("the token followed a redirect")
	}

	// A failed fetch whose answer has the token.
	f.set("", true)
	_, err = w.s.Git(t.Context(), request(c, "sync"), call("fetch", "URL"))
	if err == nil || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("failed fetch = %v, want the token redacted", err)
	} else {
		output.WriteString(err.Error())
	}

	if _, err := os.Stat(stolen); !os.IsNotExist(err) {
		t.Error("an inherited helper or hook ran")
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Error("git wrote a trace")
	}
	w.leaks(output.String())
}

// A revoke kills git and its children while they wait for the forge.
func TestRevokeStopsGit(t *testing.T) {
	w := newWorld(t)
	arrived, hold := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-hold:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(hold)
	ca := w.path("ca.pem")
	w.ok(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	w.origins["github"] = srv.URL
	w.startOK()
	c := w.grant("sync")
	ended := make(chan error, 1)
	go func() {
		_, err := w.s.Git(context.Background(), request(c, "sync"), domain.ForgeGitCall{
			Dir:     w.dir,
			Args:    func(url string) []string { return []string{"ls-remote", url} },
			Network: func(env []string, _ string) ([]string, error) { return append(env, "GIT_SSL_CAINFO="+ca), nil },
		})
		ended <- err
	}()
	<-arrived
	w.ok(w.s.End(t.Context(), c.ID, "revoked"))
	if err := <-ended; err == nil {
		t.Error("git went on after the revoke")
	}
	if w.get(c.ID).State != domain.CredentialEnded {
		t.Error("not ended")
	}
}
