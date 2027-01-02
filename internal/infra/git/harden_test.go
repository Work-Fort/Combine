package git

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

// setSecrets puts variables into the environment of this process that Git must not get.
func setSecrets(t *testing.T) {
	t.Helper()
	for _, name := range []string{"COMBINE_TEST_SECRET_ENV", "AWS_SECRET_ACCESS_KEY", "DATABASE_URL", "COMBINE_USERNAME", "GIT_TRACE2_ENV_VARS"} {
		t.Setenv(name, "leaked-value")
	}
}

// recordGit puts a program before git in PATH that records the arguments and environment
// of each call. It returns what was recorded since the last call.
func recordGit(t *testing.T) func() string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	writeScript(t, filepath.Join(bin, "git"), fmt.Sprintf("{ echo \"args: $*\"; env; } >>'%s'\nexec '%s' \"$@\"", log, git))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		out, err := os.ReadFile(log)
		if err != nil {
			t.Fatalf("no git ran: %v", err)
		}
		_ = os.Remove(log)
		return string(out)
	}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
}

func seededRepo(t *testing.T, format string) (r *Repository, commit string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "r.git")
	seedBareRepoWithCommit(t, dir, format)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if commit, err = r.RefID("refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	return r, commit
}

func TestServerFilesStayInRepository(t *testing.T) {
	base := t.TempDir()
	repos := NewRepositories(base)
	dir := repos.Path("app")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(dir, "objects", "info"), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{
		filepath.Join(dir, "objects/info/packs"): "P pack-1.pack\n",
		filepath.Join(outside, "packs"):          "secret",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"absolute":    filepath.Join(outside, "packs"),
		"relative":    "../outside/packs",
		"objects/dir": outside,
		"inside":      "objects/info/packs",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	files := Server{Repos: repos}.Files("app")
	for _, name := range []string{"objects/info/packs", "inside"} {
		if b, err := fs.ReadFile(files, name); err != nil || string(b) != "P pack-1.pack\n" {
			t.Errorf("%s: %q, %v", name, b, err)
		}
		if info, err := fs.Stat(files, name); err != nil || info.Size() != 14 {
			t.Errorf("stat %s: %v, %v", name, info, err)
		}
	}
	for _, name := range []string{"absolute", "relative", "objects/dir/packs", "../outside/packs", "missing"} {
		if b, err := fs.ReadFile(files, name); err == nil {
			t.Errorf("read %s: %q", name, b)
		}
		if _, err := fs.Stat(files, name); err == nil {
			t.Errorf("stat %s worked", name)
		}
	}
}

func TestInternalRefUpdatesRunNoHooks(t *testing.T) {
	for _, format := range []string{domain.RefFormatFiles, domain.RefFormatReftable} {
		t.Run(format, func(t *testing.T) {
			r, commit := seededRepo(t, format)
			marker := filepath.Join(t.TempDir(), "ran")
			writeScript(t, filepath.Join(r.Path, "hooks", "reference-transaction"), "echo ran >>'"+marker+"'")

			if err := r.UpdateRefCAS(t.Context(), "refs/heads/new", commit, domain.ZeroOID); err != nil {
				t.Fatal(err)
			}
			if err := r.DeleteRefCAS(t.Context(), "refs/heads/new", commit); err != nil {
				t.Fatal(err)
			}
			if err := r.SetDefaultBranch("other"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the hook ran")
			}
			// The hook does work, if Git may run it.
			runGitTestCmd(t, r.Path, "update-ref", "refs/heads/control", commit)
			if _, err := os.Stat(marker); err != nil {
				t.Errorf("the hook doesn't work: %v", err)
			}
		})
	}
}

func TestInternalCommandsGetNoSecrets(t *testing.T) {
	r, commit := seededRepo(t, domain.RefFormatFiles)
	runGitTestCmd(t, r.Path, "update-ref", "refs/heads/feature",
		runGitTestCmd(t, r.Path, "commit-tree", "-p", commit, "-m", "two", commit+"^{tree}"))
	repos := NewRepositories(filepath.Dir(r.Path))
	remote := &Remote{Repos: repos, Dir: t.TempDir()}
	up := domain.GitUpstream{URL: r.Path, Network: plainNetwork{}}
	setSecrets(t)
	recorded := recordGit(t)
	ctx := t.Context()

	for name, run := range map[string]func() error{
		"open":   func() error { _, err := Open(r.Path); return err },
		"init":   func() error { _, err := Init(filepath.Join(t.TempDir(), "n"), true); return err },
		"update": func() error { return r.UpdateRefCAS(ctx, "refs/heads/u", commit, domain.ZeroOID) },
		"browse": func() error { _, err := r.ResolveCommit(ctx, "main"); return err },
		"merge":  func() error { _, err := r.MergeBranches(ctx, "main", "feature", "", "merge"); return err },
		"rebase": func() error { _, err := r.IsAncestor(ctx, commit, "main"); return err },
		"head":   func() error { _, err := HasRefs(ctx, r.Path); return err },
		"time":   func() error { _, err := r.LatestCommitTime(); return err },
		"lfs": func() error {
			return r.EachLFSPointer(ctx, func(domain.LFSPointer) error { return nil })
		},
		"patch":       func() error { _, err := r.PatchBetween("main", "feature"); return err },
		"commits":     func() error { _, err := r.CommitsBetween("main", "feature"); return err },
		"history":     func() error { _, err := repos.LastCommits("r", commit, 20); return err },
		"head branch": func() error { _, err := repos.HeadBranch("r"); return err },
		"maintain":    func() error { return r.Maintain(ctx) },
		"server info": func() error { return UpdateServerInfo(ctx, r.Path) },
		"upstream":    func() error { _, _, err := remote.UpstreamRefs(ctx, up, "r"); return err },
		"clone":       func() error { return remote.Clone(ctx, plainNetwork{}, r.Path, "copy", true) },
	} {
		if err := run(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		log := recorded()
		if strings.Contains(log, "leaked-value") {
			t.Errorf("%s: git got a secret:\n%s", name, log)
		}
		for line := range strings.Lines(log) {
			// Git's own children also go through PATH at times, with the settings in their environment.
			if args, ok := strings.CutPrefix(line, "args: "); ok && !strings.HasPrefix(args, "-c core.hooksPath=/dev/null -c core.fsmonitor=false ") &&
				!strings.Contains(log, "GIT_CONFIG_PARAMETERS='core.hooksPath'='/dev/null'") {
				t.Errorf("%s: git may run hooks: %s", name, line)
			}
		}
	}
}

func TestBaseEnv(t *testing.T) {
	setSecrets(t)
	for name, v := range map[string]string{"PATH": "/bin", "TMPDIR": "/t", "TZ": "", "HOME": "/root", "SSL_CERT_FILE": "/ca", "https_proxy": "http://p", "GIT_DIR": "/g"} {
		t.Setenv(name, v)
	}
	for _, name := range append([]string{"SSL_CERT_DIR"}, proxyEnv...) {
		if name != "https_proxy" {
			t.Setenv(name, "")
		}
	}
	base := []string{
		"HOME=/nonexistent", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "PATH=/bin", "TMPDIR=/t",
	}
	if got := baseEnv(); !slices.Equal(got, base) {
		t.Errorf("local: %q", got)
	}
	if got, want := remoteEnv(), append(base, "SSL_CERT_FILE=/ca", "https_proxy=http://p"); !slices.Equal(got, want) {
		t.Errorf("remote: %q, want %q", got, want)
	}
}

// Only a push runs hooks. They get what the server passes on, and nothing else of its
// environment.
func TestServeHooksAndEnvironment(t *testing.T) {
	r, commit := seededRepo(t, domain.RefFormatFiles)
	runGitTestCmd(t, r.Path, "update-ref", "refs/heads/gone", commit)
	hookEnv := filepath.Join(t.TempDir(), "env")
	for _, hook := range []string{"pre-receive", "post-receive", "reference-transaction"} {
		writeScript(t, filepath.Join(r.Path, "hooks", hook), "echo hook="+hook+" >>'"+hookEnv+"'\nenv >>'"+hookEnv+"'\ncat >/dev/null")
	}
	setSecrets(t)
	t.Setenv("SSL_CERT_FILE", "/ca")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid")
	recorded := recordGit(t)
	s := Server{
		Repos: NewRepositories(filepath.Dir(r.Path)), LogDir: t.TempDir(),
		Env: func() []string { return []string{"COMBINE_HOOK_CONFIG={}"} },
	}

	var refs bytes.Buffer
	if err := s.Serve(t.Context(), domain.GitUploadPack, "r", domain.GitCall{
		Stdout: &refs, AdvertiseRefs: true, StatelessRPC: true, Env: []string{"GIT_PROTOCOL=version=1"},
	}); err != nil || !strings.Contains(refs.String(), "version 1") || !strings.Contains(refs.String(), commit) {
		t.Fatalf("fetch: %v\n%s", err, &refs)
	}
	if log := recorded(); !strings.Contains(log, "-c core.hooksPath=/dev/null upload-pack") || strings.Contains(log, "leaked-value") {
		t.Errorf("fetch ran:\n%s", log)
	}
	if b, err := os.ReadFile(hookEnv); err == nil {
		t.Errorf("fetch ran hooks:\n%s", b)
	}

	// Deleting a branch needs no pack.
	line := fmt.Sprintf("%s %s refs/heads/gone\x00report-status delete-refs", commit, domain.ZeroOID)
	if err := s.Serve(t.Context(), domain.GitReceivePack, "r", domain.GitCall{
		Stdin: strings.NewReader(fmt.Sprintf("%04x%s0000", len(line)+4, line)), Stdout: io.Discard, StatelessRPC: true,
		Env: []string{"COMBINE_REPO_NAME=r"},
	}); err != nil {
		t.Fatalf("push: %v", err)
	}
	if log := recorded(); strings.Contains(log, "core.hooksPath") {
		t.Errorf("push ran without hooks:\n%s", log)
	}
	if _, err := r.RefID("refs/heads/gone"); err == nil {
		t.Error("the push did nothing")
	}
	b, err := os.ReadFile(hookEnv)
	if err != nil {
		t.Fatal(err)
	}
	env := string(b)
	for _, want := range []string{
		"hook=pre-receive", "hook=post-receive", "COMBINE_REPO_NAME=r", "COMBINE_REPO_PATH=" + r.Path,
		"COMBINE_HOOK_CONFIG={}", "COMBINE_LOG_PATH=", "SSL_CERT_FILE=/ca", "HOME=/nonexistent",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("the hooks lack %s:\n%s", want, env)
		}
	}
	for _, bad := range []string{"leaked-value", "HTTPS_PROXY"} {
		if strings.Contains(env, bad) {
			t.Errorf("the hooks got %s:\n%s", bad, env)
		}
	}
}
