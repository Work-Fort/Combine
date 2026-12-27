// Package publicgit reads Git repositories of other servers without any
// credential, for imports. It has no way to get one: it takes nothing of the
// server's Git configuration and environment, and knows no tokens or keys. For a
// source that needs one it only prepares the Git command, and its caller runs it.
package publicgit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	maxRedirects = 5
	// maxFirstLine bounds the first line of refs, which has the capabilities.
	maxFirstLine = 65520
	maxGitError  = 16 << 10
	sizeInterval = 250 * time.Millisecond

	refsPath = "/info/refs"
	service  = "git-upload-pack"
)

// Source implements domain.PublicSource.
type Source struct {
	// NewTransport returns a transport that follows the network settings and refuses
	// private addresses when it connects. It is required.
	NewTransport func(env domain.ForgeEnv) http.RoundTripper
}

var (
	_ domain.PublicSource   = Source{}
	_ domain.SignedInSource = Source{}
)

func notPublic(format string, args ...any) error {
	return fmt.Errorf("%w: %w", domain.ErrSourceNotPublic, fmt.Errorf(format, args...))
}

// Probe implements domain.PublicSource. It makes the first request that git would
// make. Git then gets the address where that ended, and follows no redirects.
func (s Source) Probe(ctx context.Context, access domain.SourceAccess, rawURL string) (*domain.SourceRepo, error) {
	base := strings.TrimRight(rawURL, "/")
	for range maxRedirects + 1 {
		network, err := access.Check(ctx, base)
		if err != nil {
			return nil, notPublic("refused address: %w", err)
		}
		next, repo, err := s.ask(ctx, access, network, base)
		if err != nil {
			return nil, err
		}
		if repo != nil {
			return repo, nil
		}
		base = next
	}
	return nil, notPublic("too many redirects")
}

// ask makes one request. It returns the next address after a redirect.
func (s Source) ask(ctx context.Context, access domain.SourceAccess, network domain.UpstreamNetwork, base string) (string, *domain.SourceRepo, error) {
	client := &http.Client{
		Transport: s.NewTransport(domain.ForgeEnv{
			AllowPrivate: access.AllowPrivate,
			Network:      func(context.Context) (domain.UpstreamNetwork, error) { return network, nil },
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+refsPath+"?service="+service, nil)
	if err != nil {
		return "", nil, notPublic("bad address: %w", err)
	}
	req.Close = true
	// Some servers only speak the smart protocol with git.
	req.Header.Set("User-Agent", "git/2 (Combine)")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", nil, errors.Join(ctx.Err(), notPublic("no answer"))
		}
		return "", nil, notPublic("no answer: %s", network.Redact(err.Error()))
	}
	defer resp.Body.Close() //nolint: errcheck

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		to, err := resp.Location()
		if err != nil {
			return "", nil, notPublic("bad redirect: %w", err)
		}
		path, ok := strings.CutSuffix(to.Path, refsPath)
		if !ok {
			return "", nil, notPublic("a redirect to something else than a repository") // such as a sign-in page
		}
		to.Path, to.RawPath, to.RawQuery, to.Fragment = path, "", "", ""
		return to.String(), nil, nil
	default:
		return "", nil, notPublic("the server answers %d", resp.StatusCode)
	}
	if t := resp.Header.Get("Content-Type"); t != "application/x-"+service+"-advertisement" {
		return "", nil, notPublic("the server doesn't answer like a Git server")
	}
	capabilities, err := readCapabilities(resp.Body)
	if err != nil {
		return "", nil, notPublic("read the refs: %w", err)
	}
	repo := &domain.SourceRepo{URL: base}
	for _, c := range capabilities {
		if format, ok := strings.CutPrefix(c, "object-format="); ok && format != "sha1" {
			return "", nil, fmt.Errorf("%w: object format %q", domain.ErrSourceUnsupported, format)
		}
		if branch, ok := strings.CutPrefix(c, "symref=HEAD:refs/heads/"); ok {
			repo.DefaultBranch = branch
		}
	}
	return "", repo, nil
}

// readCapabilities reads the first ref, which has them behind a NUL.
func readCapabilities(r io.Reader) ([]string, error) {
	in := bufio.NewReader(r)
	for range 3 { // "# service", the end of that part, and the first ref
		var size [4]byte
		if _, err := io.ReadFull(in, size[:]); err != nil {
			return nil, err
		}
		n, err := strconv.ParseUint(string(size[:]), 16, 16)
		if err != nil || n > maxFirstLine {
			return nil, errors.New("not a list of refs")
		}
		if n <= 4 {
			continue
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(in, line); err != nil {
			return nil, err
		}
		if _, capabilities, ok := bytes.Cut(line, []byte{0}); ok {
			return strings.Fields(string(capabilities)), nil
		}
	}
	return nil, errors.New("no capabilities")
}

// refused is what git says if a server wants a sign-in or hides the repository.
var refused = regexp.MustCompile(`(?i)authentication failed|could not read (username|password)|unable to get password|terminal prompts disabled|returned error: 40[134]|HTTP 40[134]\b|repository .* not found`)

// Fetch implements domain.PublicSource.
func (s Source) Fetch(ctx context.Context, access domain.SourceAccess, rawURL string, staged domain.StagedRepo, maxBytes int64, progress func(int64)) error {
	return s.FetchWith(ctx, access, rawURL, staged, maxBytes, progress, func(ctx context.Context, call domain.ForgeGitCall) error {
		return runAnonymous(ctx, rawURL, call)
	})
}

// FetchWith implements domain.SignedInSource.
func (s Source) FetchWith(ctx context.Context, access domain.SourceAccess, rawURL string, staged domain.StagedRepo, maxBytes int64, progress func(int64),
	run func(context.Context, domain.ForgeGitCall) error,
) error {
	network, err := access.Check(ctx, rawURL)
	if err != nil {
		return notPublic("refused address: %w", err)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return notPublic("not a public HTTPS address")
	}
	proxy, err := network.ProxyURL(u)
	if err != nil {
		return err
	}
	settings := []string{
		"core.hooksPath=/dev/null",
		"core.fsmonitor=false",
		// This also stops http-alternates, which name other servers.
		"http.followRedirects=false",
		"http.sslVerify=true",
		"protocol.allow=never",
		"protocol.https.allow=always",
		"transfer.bundleURI=false",
		"fetch.recurseSubmodules=false",
		"fetch.unpackLimit=1", // one pack instead of many files
		"gc.auto=0",
		"maintenance.auto=false",
	}
	if proxy == nil {
		pin, err := pinned(ctx, access, u)
		if err != nil {
			return err
		}
		if pin != "" {
			settings = append(settings, "http.curloptResolve="+pin)
		}
	}
	call := domain.ForgeGitCall{
		Dir: string(staged),
		Args: func(address string) []string {
			args := []string{"--git-dir", string(staged)}
			for _, kv := range settings {
				args = append(args, "-c", kv)
			}
			return append(args, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules",
				"--end-of-options", address, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
		},
		Network: func(env []string, address string) ([]string, error) {
			env, err := network.GitEnv(env, address)
			if err == nil && proxy != nil && !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "https_proxy=") }) {
				env = append(env, "https_proxy="+proxy.String())
			}
			return env, err
		},
	}

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	measured := make(chan struct{})
	go func() {
		defer close(measured)
		watchSize(ctx, string(staged), maxBytes, progress, func() { stop(domain.ErrSourceTooLarge) })
	}()
	err = run(ctx, call)
	cause := context.Cause(ctx)
	stop(nil)
	<-measured
	if cause != nil {
		return cause
	}
	if err != nil {
		if text := network.Redact(err.Error()); refused.MatchString(text) {
			return notPublic("%s", text)
		} else if text != err.Error() {
			return errors.New(text) // without the original, which has more
		}
		return err
	}
	size, err := diskSize(string(staged))
	if err != nil {
		return err
	}
	progress(size)
	if size > maxBytes {
		return domain.ErrSourceTooLarge
	}
	return nil
}

// runAnonymous runs git without any credential.
func runAnonymous(ctx context.Context, rawURL string, call domain.ForgeGitCall) error {
	// Nothing of the server's environment, which can have helpers, trace settings and
	// the server's own secrets. No home, so no .netrc either.
	env, err := call.Network([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}, rawURL)
	if err != nil {
		return err
	}
	args := append([]string{"-c", "credential.helper=", "-c", "credential.interactive=false", "-c", "core.askPass="}, call.Args(rawURL)...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = call.Dir, env
	stderr := &limited{max: maxGitError}
	cmd.Stderr = stderr
	// Git's own children must end with it, and git with this server.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	// The kernel sends Pdeathsig when the thread that started git ends.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start git: %w", err)
	}
	err = cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // nothing of it may go on
	if err != nil {
		return fmt.Errorf("git fetch: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// pinned looks the host up and returns its addresses for http.curloptResolve, so
// that git connects to exactly what was checked.
func pinned(ctx context.Context, access domain.SourceAccess, u *url.URL) (string, error) {
	if _, err := netip.ParseAddr(u.Hostname()); err == nil {
		return "", nil // access.Check saw it
	}
	found, err := access.Resolver.LookupHost(ctx, u.Hostname())
	if err != nil || len(found) == 0 {
		return "", notPublic("the host can't be looked up")
	}
	addresses := make([]string, 0, len(found))
	for _, a := range found {
		a = a.Unmap()
		if !access.AllowPrivate && domain.IsBlockedUpstreamIP(a) {
			return "", notPublic("the host has a private address")
		}
		if a.Is6() {
			addresses = append(addresses, "["+a.WithZone("").String()+"]")
		} else {
			addresses = append(addresses, a.String())
		}
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port) + ":" + strings.Join(addresses, ","), nil
}

// watchSize reports the size of dir until ctx is done, and calls over once if it is
// above maxBytes.
func watchSize(ctx context.Context, dir string, maxBytes int64, progress func(int64), over func()) {
	tick := time.NewTicker(sizeInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		size, err := diskSize(dir)
		if err != nil {
			continue
		}
		progress(size)
		if size > maxBytes {
			over()
			return
		}
	}
}

// diskSize adds up the files below dir. Git may remove some meanwhile.
func diskSize(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path != dir {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil {
			size += info.Size()
		}
		return err
	})
	return size, err
}

// limited keeps the first max bytes.
type limited struct {
	buf bytes.Buffer
	max int
}

func (l *limited) String() string { return l.buf.String() }

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
