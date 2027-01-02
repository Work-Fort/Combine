package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

var (
	// DiffMaxFiles is the maximum number of files to show in a diff.
	DiffMaxFiles = 1000
	// DiffMaxFileLines is the maximum number of lines to show in a file diff.
	DiffMaxFileLines = 1000
	// DiffMaxLineChars is the maximum number of characters to show in a line diff.
	DiffMaxLineChars = 1000
)

// Repository is a Git repository on disk.
type Repository struct {
	Path   string
	IsBare bool
}

// Init initializes and opens a new git repository with the default reftable backend.
func Init(path string, bare bool) (*Repository, error) {
	return InitWithRefFormat(context.Background(), path, bare, domain.RefFormatReftable)
}

// InitWithRefFormat initializes (or opens if already cloned) a git repository
// using refFormat ("reftable" or "files") and applies bare-repo throughput config.
func InitWithRefFormat(ctx context.Context, path string, bare bool, refFormat string) (*Repository, error) {
	if bare {
		path = strings.TrimSuffix(path, ".git") + ".git"
	}
	if refFormat == "" {
		refFormat = domain.RefFormatReftable
	}
	if err := domain.ValidateRefFormat(refFormat); err != nil {
		return nil, err
	}

	// ImportRepository runs git clone before calling CreateRepository/Init.
	// Re-running git init --ref-format on an already initialized repo fails when
	// the existing ref format differs, so skip init when HEAD already exists.
	headCheckPath := filepath.Join(path, "HEAD")
	if !bare {
		headCheckPath = filepath.Join(path, ".git", "HEAD")
	}
	if _, err := os.Stat(headCheckPath); err != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create repo parent dir: %w", err)
		}
		args := []string{"init"}
		if bare {
			args = append(args, "--bare")
		}
		args = append(args, "--ref-format="+refFormat, path)
		cmd := internalCommand(ctx, "", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git init --ref-format=%s: %w: %s", refFormat, err, strings.TrimSpace(string(out)))
		}
	}

	if bare {
		if err := ApplyThroughputConfig(ctx, path); err != nil {
			return nil, err
		}
	}
	return Open(path)
}

// RefFormat returns the active Git ref storage format ("reftable" or "files").
func (r *Repository) RefFormat(ctx context.Context) (string, error) {
	return repoRefFormat(ctx, r.Path)
}

func repoRefFormat(ctx context.Context, repoPath string) (string, error) {
	cmd := internalCommand(ctx, repoPath, "rev-parse", "--show-ref-format")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("rev-parse --show-ref-format: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// MigrateRefs converts repoPath to targetFormat ("reftable" or "files") if needed.
// It returns true if a migration was performed, or false if already in targetFormat.
func MigrateRefs(ctx context.Context, repoPath, targetFormat string) (bool, error) {
	if err := domain.ValidateRefFormat(targetFormat); err != nil {
		return false, err
	}
	cur, err := repoRefFormat(ctx, repoPath)
	if err != nil {
		return false, err
	}
	if cur == targetFormat {
		return false, nil
	}

	cmd := internalCommand(ctx, repoPath, "refs", "migrate", "--ref-format="+targetFormat)
	if out, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("git refs migrate --ref-format=%s: %w: %s", targetFormat, err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

var throughputLocalConfig = [][2]string{
	{"receive.autogc", "false"},
	{"gc.auto", "0"},
	{"maintenance.auto", "false"},
	{"core.commitGraph", "true"},
	{"core.multiPackIndex", "true"},
	{"pack.useBitmaps", "true"},
	{"pack.useBitmapBoundaryTraversal", "true"},
	{"pack.allowPackReuse", "false"},
	{"repack.writeBitmaps", "true"},
	{"pack.writeBitmapHashCache", "true"},
	{"pack.writeBitmapLookupTable", "true"},
}

// ApplyThroughputConfig sets high-concurrency Git serving and maintenance config
// keys via `git config --local` without rewriting the raw config file.
func ApplyThroughputConfig(ctx context.Context, repoPath string) error {
	for _, kv := range throughputLocalConfig {
		if err := SetLocalConfig(ctx, repoPath, kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// DisableMultiPackReuse corrects repositories configured by earlier versions,
// which stored pack.allowPackReuse=multi. Git commands that run without the
// serving flags, such as pushes to an upstream, read the stored value. Any other
// value is left alone.
func DisableMultiPackReuse(ctx context.Context, repoPath string) error {
	cmd := internalCommand(ctx, repoPath, "config", "--local", "--get", "pack.allowPackReuse")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return nil // not set
		}
		return fmt.Errorf("git config --get pack.allowPackReuse: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(string(out)), "multi") {
		return nil
	}
	return SetLocalConfig(ctx, repoPath, "pack.allowPackReuse", "false")
}

// SetLocalConfig sets a single local Git configuration key in repoPath.
func SetLocalConfig(ctx context.Context, repoPath, key, value string) error {
	cmd := internalCommand(ctx, repoPath, "config", "--local", key, value)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git config --local %s: %w: %s", key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Open opens a git repository at the given path.
func Open(path string) (*Repository, error) {
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return nil, os.ErrNotExist
	}
	gp, err := (&Repository{Path: path}).gitOutput(context.Background(), nil, "rev-parse", "--git-dir")
	if err != nil || (gp != "." && gp != ".git") {
		return nil, ErrNotAGitRepository
	}
	return &Repository{Path: path, IsBare: gp == "."}, nil
}

// RefID returns the object ID of a full ref name such as
// "refs/heads/main", or domain.ErrReferenceNotExist.
func (r *Repository) RefID(ref string) (string, error) {
	out, err := r.gitOutput(context.Background(), nil, "show-ref", "--verify", "--end-of-options", ref)
	if err != nil {
		if strings.Contains(err.Error(), "not a valid ref") {
			return "", domain.ErrReferenceNotExist
		}
		return "", err
	}
	id, _, _ := strings.Cut(out, " ")
	return id, nil
}

// HEAD returns the HEAD reference for a repository.
func (r *Repository) HEAD() (*Reference, error) {
	rn, err := r.SymbolicRef(context.Background(), HEAD, "")
	if err != nil {
		return nil, err
	}
	hash, err := r.RefID(rn)
	if err != nil {
		return nil, err
	}
	return &Reference{ID: hash, Refspec: rn}, nil
}

// SymbolicRef returns the ref that the symbolic ref called name stands for, or makes it
// stand for ref unless that is empty.
func (r *Repository) SymbolicRef(ctx context.Context, name, ref string) (string, error) {
	args := []string{"symbolic-ref", name}
	if ref != "" {
		args = append(args, ref)
	}
	return r.gitOutput(ctx, nil, args...)
}

// DefaultBranch returns the short branch name targeted by HEAD (or "" if unborn).
func (r *Repository) DefaultBranch() string {
	rn, err := r.SymbolicRef(context.Background(), HEAD, "")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(rn), "refs/heads/")
}

// IsAncestor reports whether ancestor is an ancestor commit of descendant.
func (r *Repository) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	cmd := internalCommand(ctx, r.Path, "merge-base", "--is-ancestor", ancestor, descendant)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w", err)
}

// RefIDs returns a map of full refname -> object ID for refs matching prefix.
func (r *Repository) RefIDs(ctx context.Context, prefix string) (map[string]string, error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname)"}
	if prefix != "" {
		args = append(args, prefix)
	}
	cmd := internalCommand(ctx, r.Path, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("for-each-ref: %w: %s", err, strings.TrimSpace(string(out)))
	}
	refs := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 2 {
			refs[fields[0]] = fields[1]
		}
	}
	return refs, nil
}
