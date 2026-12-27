package git

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// cleanCommand returns a git command for the repository at path that ignores the
// repository and quarantine of a hook it may run in.
func cleanCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", path}, args...)...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		return name == "GIT_DIR" || name == "GIT_QUARANTINE_PATH" || name == "GIT_OBJECT_DIRECTORY" || name == "GIT_ALTERNATE_OBJECT_DIRECTORIES"
	})
	return cmd
}

// HasRefs reports whether the repository at path has any ref.
func HasRefs(ctx context.Context, path string) (bool, error) {
	var stderr bytes.Buffer
	cmd := cleanCommand(ctx, path, "for-each-ref", "--count=1", "--format=%(refname)")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("list refs: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// SetHead makes branch the default branch of the repository at path. The branch
// need not exist. Inside a hook, git refuses to change refs while the pushed
// objects are in quarantine. HEAD names no object, so this is safe there.
func SetHead(ctx context.Context, path, branch string) error {
	if out, err := cleanCommand(ctx, path, "symbolic-ref", "HEAD", "refs/heads/"+branch).CombinedOutput(); err != nil {
		return fmt.Errorf("set default branch: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// HasBranch reports whether the repository at path has this branch.
func HasBranch(ctx context.Context, path, branch string) (bool, error) {
	ref := "refs/heads/" + branch
	out, err := cleanCommand(ctx, path, "for-each-ref", "--format=%(refname)", ref).Output()
	if err != nil {
		return false, fmt.Errorf("look up branch: %w", err)
	}
	// The pattern also matches what is below it.
	return slices.Contains(strings.Split(string(out), "\n"), ref), nil
}
