// Package credgit runs git with a person's forge token, which git gets from a
// credential helper of Combine.
package credgit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	helperFD     = 3 // the first of exec.Cmd.ExtraFiles
	maxGitOutput = 8 << 20
	maxGitError  = 4 << 10
)

// Git runs git on this machine.
type Git struct {
	// Helper is the command that git runs as its credential helper. It must call
	// RunHelper.
	Helper []string
	// RepoDir returns the directory of a repository that Combine hosts.
	RepoDir func(name string) string
}

// RunWithToken implements domain.ForgeGit. Git gets the token from RunHelper
// over a socket that only this call has.
func (g Git) RunWithToken(ctx context.Context, origin, repository string, token domain.ForgeToken, call domain.ForgeGitCall) (string, error) {
	if token.Reveal() == "" {
		return "", errors.New("the git call has no token") // never without one instead
	}
	return g.run(ctx, origin, repository, token, call)
}

// RunPublic implements domain.ForgeGit. If git asks for a credential, RunHelper tells
// it to stop.
func (g Git) RunPublic(ctx context.Context, origin, repository string, call domain.ForgeGitCall) (string, error) {
	return g.run(ctx, origin, repository, domain.ForgeToken{}, call)
}

func (g Git) run(ctx context.Context, origin, repository string, token domain.ForgeToken, call domain.ForgeGitCall) (string, error) {
	o, err := url.Parse(origin)
	if err != nil || o.Scheme != "https" || o.Host == "" || o.User != nil || strings.Trim(o.Path, "/") != "" {
		return "", errors.New("the origin of the forge must be https://HOST")
	}
	if len(g.Helper) == 0 || !domain.ValidForgeRepository(repository) {
		return "", errors.New("the git call isn't set up")
	}
	dir := call.Dir
	if call.Repo != "" {
		if g.RepoDir == nil || dir != "" {
			return "", errors.New("the git call isn't set up")
		}
		dir = g.RepoDir(call.Repo)
	}
	path := repository + ".git"
	rawURL := "https://" + o.Host + "/" + path

	// Nothing of the server's environment, which can have helpers, trace
	// settings and the server's own secrets.
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}
	if call.Network != nil {
		if env, err = call.Network(env, rawURL); err != nil {
			return "", err
		}
	}

	quoted := make([]string, 0, len(g.Helper)+1)
	for _, h := range append(append([]string{}, g.Helper...), strconv.Itoa(helperFD)) {
		quoted = append(quoted, "'"+strings.ReplaceAll(h, "'", `'\''`)+"'")
	}
	var args []string
	for _, kv := range []string{
		"credential.helper=", // drops the ones of the repository
		"credential.helper=!" + strings.Join(quoted, " "),
		"credential.useHttpPath=true",
		"credential." + rawURL + ".useHttpPath=true",
		"credential.interactive=false",
		"core.askPass=",
		"core.hooksPath=/dev/null",
		"core.fsmonitor=false",
		"http.followRedirects=false",
		"http." + rawURL + ".followRedirects=false",
		"http." + rawURL + ".sslVerify=true",
		"protocol.allow=never",
		"protocol.https.allow=always",
		"fetch.recurseSubmodules=false",
		"push.recurseSubmodules=no",
		// They would go on after the call, with its socket.
		"gc.auto=0",
		"maintenance.auto=false",
	} {
		args = append(args, "-c", kv)
	}
	args = append(args, call.Args(rawURL)...)

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("socket for the credential helper: %w", err)
	}
	mine, theirs := os.NewFile(uintptr(fds[0]), "credentials"), os.NewFile(uintptr(fds[1]), "helper")
	defer mine.Close()   //nolint:errcheck
	defer theirs.Close() //nolint:errcheck

	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = dir, env, []*os.File{theirs}
	stdout, stderr := &limited{max: maxGitOutput}, &limited{max: maxGitError * 4}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	// Git's own children must end with it, and git with this server.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	// The kernel sends Pdeathsig when the thread that started git ends.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start git: %w", err)
	}
	_ = theirs.Close()
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveHelper(mine, o.Host, path, token)
	}()
	err = cmd.Wait()
	_ = mine.Close()
	<-served
	// Nothing of this call may keep the socket or go on.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)

	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		// Redacted before it is cut, or half a token could stay.
		text := strings.TrimSpace(token.Redact(stderr.String()))
		if len(text) > maxGitError {
			text = text[:maxGitError]
		}
		return "", fmt.Errorf("git failed: %w: %s", err, text)
	}
	if stdout.over {
		return "", errors.New("the output of git is too long")
	}
	return token.Redact(stdout.String()), nil
}

// limited keeps the first max bytes.
type limited struct {
	buf  bytes.Buffer // not embedded: its ReadFrom would skip the limit
	max  int
	over bool
}

func (l *limited) String() string { return l.buf.String() }

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); len(p) > room {
		l.over = true
		l.buf.Write(p[:room])
		return len(p), nil
	}
	return l.buf.Write(p)
}

// serveHelper answers each request of the helper once: with the token only for
// exactly this repository over https.
func serveHelper(conn io.ReadWriter, host, path string, token domain.ForgeToken) {
	buf := make([]byte, 16<<10)
	for {
		n, err := conn.Read(buf)
		if err != nil || n == 0 {
			return
		}
		// Without an answer git must not look anywhere else.
		answer := "quit=1\n"
		if a := attributes(bytes.NewReader(buf[:n])); token.Reveal() != "" && a["protocol"] == "https" && a["host"] == host && a["path"] == path {
			answer = "username=" + token.User() + "\npassword=" + token.Reveal() + "\n"
		}
		if _, err := conn.Write([]byte(answer)); err != nil {
			return
		}
	}
}

func attributes(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			if _, dup := out[k]; dup && !strings.HasSuffix(k, "[]") {
				return nil
			}
			out[k] = v
		}
	}
	return out
}

// RunHelper is the credential helper that git runs. args are the number of the
// inherited socket and git's operation. It ignores requests to store or erase.
func RunHelper(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 2 {
		return errors.New("this command is only for git, started by Combine")
	}
	if args[1] != "get" {
		return nil
	}
	fd, err := strconv.Atoi(args[0])
	if err != nil || fd < helperFD {
		return errors.New("not a socket of Combine")
	}
	conn := os.NewFile(uintptr(fd), "credentials")
	defer conn.Close() //nolint:errcheck
	request, err := io.ReadAll(io.LimitReader(in, 16<<10))
	if err != nil {
		return err
	}
	if _, err := conn.Write(request); err != nil {
		return errors.New("Combine doesn't answer")
	}
	buf := make([]byte, 16<<10)
	n, err := conn.Read(buf)
	if err != nil {
		return errors.New("Combine doesn't answer")
	}
	_, err = out.Write(buf[:n])
	return err
}
