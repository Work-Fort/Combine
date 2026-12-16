package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/app/network"
	"github.com/Work-Fort/Combine/internal/infra/git"
)

// mirrorFetchTimeout limits each git command that updates a mirror.
const mirrorFetchTimeout = time.Minute

// UpdateMirror fetches a pull mirror from its remote.
func (d *Backend) UpdateMirror(ctx context.Context, net *network.Snapshot, r *git.Repository) error {
	cfg, err := r.Config()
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
			return d.runRemoteGit(ctx, net, remote, r.Path, args...)
		}())
	}
	return errors.Join(errs...)
}

// cloneRemote clones remote into the new bare repository at path.
func (d *Backend) cloneRemote(ctx context.Context, net *network.Snapshot, remote, path string, mirror bool) error {
	args := []string{"clone", "--bare", "--quiet"}
	if mirror {
		args = append(args, "--mirror")
	}
	return d.runRemoteGit(ctx, net, remote, "", append(args, "--end-of-options", remote, path)...)
}

// runRemoteGit runs a git command that talks to remote.
func (d *Backend) runRemoteGit(ctx context.Context, net *network.Snapshot, remote, dir string, args ...string) error {
	env, err := net.GitEnv(os.Environ(), remote)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(env, fmt.Sprintf(`GIT_SSH_COMMAND=ssh -o UserKnownHostsFile="%s" -o StrictHostKeyChecking=no -i "%s"`,
		d.cfg.SSHKnownHostsPath, d.cfg.SSHClientKeyPath))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", args[0], err, net.Redact(strings.TrimSpace(string(out))))
	}
	return nil
}
