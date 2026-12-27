package git

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// mirrorFetchTimeout limits each git command that updates a mirror.
const mirrorFetchTimeout = time.Minute

// Remote is the domain.GitRemote that runs git.
type Remote struct {
	Repos *Repositories
	// Dir is where commands run that need no repository.
	Dir string
	// SSHKeyPath and SSHKnownHostsPath are the files that ssh uses.
	SSHKeyPath, SSHKnownHostsPath string
}

var _ domain.GitRemote = (*Remote)(nil)

// Clone implements domain.GitRemote.
func (m *Remote) Clone(ctx context.Context, net domain.GitNetwork, remote, repo string, mirror bool) error {
	args := []string{"clone", "--bare", "--quiet"}
	if mirror {
		args = append(args, "--mirror")
	}
	return m.runMirror(ctx, net, remote, "", append(args, "--end-of-options", remote, m.Repos.Path(repo))...)
}

// FetchMirror implements domain.GitRemote.
func (m *Remote) FetchMirror(ctx context.Context, net domain.GitNetwork, repo string) error {
	dir := m.Repos.Path(repo)
	cfg, err := (&Repository{Path: dir}).Config()
	if err != nil {
		return fmt.Errorf("read git config: %w", err)
	}
	remote := cfg.Section("remote").Subsection("origin").Option("url")
	var errs []error
	for _, args := range [][]string{
		{"fetch", "--prune"},            // fetch prune before updating remote
		{"remote", "update", "--prune"}, // update remote and prune remote refs
	} {
		errs = append(errs, func() error {
			ctx, cancel := context.WithTimeout(ctx, mirrorFetchTimeout)
			defer cancel()
			return m.runMirror(ctx, net, remote, dir, args...)
		}())
	}
	return errors.Join(errs...)
}

// runMirror runs a git command that talks to remote.
func (m *Remote) runMirror(ctx context.Context, net domain.GitNetwork, remote, dir string, args ...string) error {
	env, err := net.GitEnv(os.Environ(), remote)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(env, m.sshCommand())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, net.Redact(strings.TrimSpace(string(out))))
	}
	return nil
}

func (m *Remote) sshCommand() string {
	return fmt.Sprintf(`GIT_SSH_COMMAND=ssh -o UserKnownHostsFile="%s" -o StrictHostKeyChecking=no -i "%s"`,
		m.SSHKnownHostsPath, m.SSHKeyPath)
}

// upstreamEnv returns the environment for a git command that talks to up. The
// token is only in there, never in the arguments.
func (m *Remote) upstreamEnv(up domain.GitUpstream) ([]string, error) {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_CONFIG_") })
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0")
	if up.SSH {
		return append(env, m.sshCommand()), nil
	}
	env, err := up.Network.GitEnv(env, up.URL)
	if err != nil || up.Token == "" {
		return env, err
	}
	u, err := url.Parse(strings.TrimSpace(up.URL))
	if err != nil || u.Host == "" {
		return nil, errors.New("the upstream URL has no host to send the token to")
	}
	return append(env,
		"GIT_CONFIG_COUNT=1",
		fmt.Sprintf("GIT_CONFIG_KEY_0=http.https://%s/.extraHeader", strings.ToLower(u.Host)),
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+up.Token)),
	), nil
}

// upstreamCommand returns a git command that talks to up from inside dir.
func (m *Remote) upstreamCommand(ctx context.Context, up domain.GitUpstream, dir string, args ...string) (*exec.Cmd, error) {
	env, err := m.upstreamEnv(up)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	return cmd, nil
}

// UpstreamRefs implements domain.GitRemote.
func (m *Remote) UpstreamRefs(ctx context.Context, up domain.GitUpstream, repo string) (heads, tags map[string]string, err error) {
	cmd, err := m.upstreamCommand(ctx, up, m.Repos.Path(repo), "ls-remote", "--heads", "--tags", up.URL)
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, nil, fmt.Errorf("git ls-remote upstream: %w: %s", err, up.Network.Redact(strings.TrimSpace(string(out))))
	}
	heads = make(map[string]string)
	tags = make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		oid, ref := fields[0], fields[1]
		if strings.HasSuffix(ref, "^{}") {
			continue
		}
		if head, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			heads[head] = oid
		} else if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
			tags[tag] = oid
		}
	}
	return heads, tags, nil
}

// UpstreamDefaultBranch implements domain.GitRemote.
func (m *Remote) UpstreamDefaultBranch(ctx context.Context, up domain.GitUpstream) (string, error) {
	def, _, err := m.lsRemoteHead(ctx, up, m.Dir, "")
	return def, err
}

// UpstreamBranch implements domain.GitRemote.
func (m *Remote) UpstreamBranch(ctx context.Context, up domain.GitUpstream, repo, branch string) (defaultBranch, commit string, err error) {
	return m.lsRemoteHead(ctx, up, m.Repos.Path(repo), "refs/heads/"+branch)
}

// lsRemoteHead returns the default branch of up and what ref, if any, is at.
func (m *Remote) lsRemoteHead(ctx context.Context, up domain.GitUpstream, dir, ref string) (defaultBranch, oid string, err error) {
	args := []string{"ls-remote", "--symref", up.URL, "HEAD"}
	if ref != "" {
		args = append(args, ref)
	}
	cmd, err := m.upstreamCommand(ctx, up, dir, args...)
	if err != nil {
		return "", "", err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("git ls-remote upstream: %w: %s", err, up.Network.Redact(strings.TrimSpace(stderr.String())))
	}
	for _, line := range strings.Split(string(out), "\n") {
		value, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		// Patterns also match longer refs that end in them, so compare exactly.
		if head, isSymref := strings.CutPrefix(value, "ref: refs/heads/"); isSymref {
			if name == "HEAD" {
				defaultBranch = head
			}
		} else if name == ref {
			oid = value
		}
	}
	return defaultBranch, oid, nil
}

// FetchUpstream implements domain.GitRemote.
func (m *Remote) FetchUpstream(ctx context.Context, up domain.GitUpstream, repo string, branches, tags []string) error {
	refspecs := make([]string, 0, len(branches)+len(tags))
	for _, b := range branches {
		refspecs = append(refspecs, fmt.Sprintf("refs/heads/%s:refs/remotes/upstream/heads/%s", b, b))
	}
	for _, t := range tags {
		refspecs = append(refspecs, fmt.Sprintf("refs/tags/%s:refs/remotes/upstream/tags/%s", t, t))
	}
	slices.Sort(refspecs)
	cmd, err := m.upstreamCommand(ctx, up, m.Repos.Path(repo), append([]string{"fetch", "--no-tags", up.URL}, refspecs...)...)
	if err != nil {
		return err
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch upstream: %w: %s", err, up.Network.Redact(strings.TrimSpace(string(out))))
	}
	return nil
}

// PushUpstream implements domain.GitRemote. It pushes to exactly one branch
// (never --all, --mirror, --tags or --force).
func (m *Remote) PushUpstream(ctx context.Context, up domain.GitUpstream, repo, commit, branch, lease string) error {
	args := []string{"push"}
	if lease != "" {
		args = append(args, fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", branch, lease))
	}
	return m.push(ctx, up, repo, append(args, up.URL, fmt.Sprintf("%s:refs/heads/%s", commit, branch))...)
}

// DeleteUpstreamBranch implements domain.GitRemote.
func (m *Remote) DeleteUpstreamBranch(ctx context.Context, up domain.GitUpstream, repo, branch, expected string) error {
	// A URL, not a named remote, so no local ref is updated.
	return m.push(ctx, up, repo, "push",
		fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", branch, expected), up.URL, ":refs/heads/"+branch)
}

func (m *Remote) push(ctx context.Context, up domain.GitUpstream, repo string, args ...string) error {
	cmd, err := m.upstreamCommand(ctx, up, m.Repos.Path(repo), args...)
	if err != nil {
		return err
	}
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	output := up.Network.Redact(strings.TrimSpace(string(out)))
	lower := strings.ToLower(output)
	return &domain.GitPushError{
		Output: output, Err: err,
		Rejected:       strings.Contains(lower, "rejected"),
		NonFastForward: strings.Contains(lower, "non-fast-forward"),
		FetchFirst:     strings.Contains(lower, "fetch first"),
	}
}
