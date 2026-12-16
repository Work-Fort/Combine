package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aymanbagabas/git-module"
)

const (
	// RefFormatReftable configures Git repositories to store refs using reftable.
	RefFormatReftable = "reftable"
	// RefFormatFiles configures Git repositories to store refs using loose files + packed-refs.
	RefFormatFiles = "files"
	// ZeroOID is the all-zeros Git object ID used for create-only CAS ref updates.
	ZeroOID = "0000000000000000000000000000000000000000"
)

var (
	// DiffMaxFiles is the maximum number of files to show in a diff.
	DiffMaxFiles = 1000
	// DiffMaxFileLines is the maximum number of lines to show in a file diff.
	DiffMaxFileLines = 1000
	// DiffMaxLineChars is the maximum number of characters to show in a line diff.
	DiffMaxLineChars = 1000
)

// Repository is a wrapper around git.Repository with helper methods.
type Repository struct {
	*git.Repository
	Path   string
	IsBare bool
}

// Clone clones a repository.
func Clone(src, dst string, opts ...git.CloneOptions) error {
	return git.Clone(src, dst, opts...)
}

// ValidateRefFormat checks whether format is a supported Git ref backend.
func ValidateRefFormat(format string) error {
	switch format {
	case RefFormatReftable, RefFormatFiles:
		return nil
	default:
		return fmt.Errorf("unsupported git ref format %q (expected %q or %q)", format, RefFormatReftable, RefFormatFiles)
	}
}

// Init initializes and opens a new git repository with the default reftable backend.
func Init(path string, bare bool) (*Repository, error) {
	return InitWithRefFormat(context.Background(), path, bare, RefFormatReftable)
}

// InitWithRefFormat initializes (or opens if already cloned) a git repository
// using refFormat ("reftable" or "files") and applies bare-repo throughput config.
func InitWithRefFormat(ctx context.Context, path string, bare bool, refFormat string) (*Repository, error) {
	if bare {
		path = strings.TrimSuffix(path, ".git") + ".git"
	}
	if refFormat == "" {
		refFormat = RefFormatReftable
	}
	if err := ValidateRefFormat(refFormat); err != nil {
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
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-ref-format")
	cmd.Dir = repoPath
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("rev-parse --show-ref-format: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// MigrateRefs converts repoPath to targetFormat ("reftable" or "files") if needed.
// It returns true if a migration was performed, or false if already in targetFormat.
func MigrateRefs(ctx context.Context, repoPath, targetFormat string) (bool, error) {
	if err := ValidateRefFormat(targetFormat); err != nil {
		return false, err
	}
	cur, err := repoRefFormat(ctx, repoPath)
	if err != nil {
		return false, err
	}
	if cur == targetFormat {
		return false, nil
	}

	cmd := exec.CommandContext(ctx, "git", "refs", "migrate", "--ref-format="+targetFormat)
	cmd.Dir = repoPath
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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
	cmd := exec.CommandContext(ctx, "git", "config", "--local", "--get", "pack.allowPackReuse")
	cmd.Dir = repoPath
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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
	cmd := exec.CommandContext(ctx, "git", "config", "--local", key, value)
	cmd.Dir = repoPath
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git config --local %s: %w: %s", key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitDir(r *git.Repository) (string, error) {
	return r.RevParse("--git-dir")
}

// Open opens a git repository at the given path.
func Open(path string) (*Repository, error) {
	repo, err := git.Open(path)
	if err != nil {
		return nil, err
	}
	gp, err := gitDir(repo)
	if err != nil || (gp != "." && gp != ".git") {
		return nil, ErrNotAGitRepository
	}
	return &Repository{
		Repository: repo,
		Path:       path,
		IsBare:     gp == ".",
	}, nil
}

// HEAD returns the HEAD reference for a repository.
func (r *Repository) HEAD() (*Reference, error) {
	rn, err := r.Repository.SymbolicRef(git.SymbolicRefOptions{Name: "HEAD"})
	if err != nil {
		return nil, err
	}
	hash, err := r.ShowRefVerify(rn)
	if err != nil {
		return nil, err
	}
	return &Reference{
		Reference: &git.Reference{
			ID:      hash,
			Refspec: rn,
		},
		path: r.Path,
	}, nil
}

// References returns the references for a repository.
func (r *Repository) References() ([]*Reference, error) {
	refs, err := r.ShowRef()
	if err != nil {
		return nil, err
	}
	rrefs := make([]*Reference, 0, len(refs))
	for _, ref := range refs {
		rrefs = append(rrefs, &Reference{
			Reference: ref,
			path:      r.Path,
		})
	}
	return rrefs, nil
}

// LsTree returns the tree for the given reference.
func (r *Repository) LsTree(ref string) (*Tree, error) {
	tree, err := r.Repository.LsTree(ref)
	if err != nil {
		return nil, err
	}
	return &Tree{
		Tree:       tree,
		Path:       "",
		Repository: r,
	}, nil
}

// Tree returns the tree for the given reference.
func (r *Repository) Tree(ref *Reference) (*Tree, error) {
	if ref == nil {
		rref, err := r.HEAD()
		if err != nil {
			return nil, err
		}
		ref = rref
	}
	return r.LsTree(ref.ID)
}

// TreePath returns the tree for the given path.
func (r *Repository) TreePath(ref *Reference, path string) (*Tree, error) {
	path = filepath.Clean(path)
	if path == "." {
		path = ""
	}
	if path == "" {
		return r.Tree(ref)
	}
	t, err := r.Tree(ref)
	if err != nil {
		return nil, err
	}
	return t.SubTree(path)
}

// Diff returns the diff for the given commit.
func (r *Repository) Diff(commit *Commit) (*Diff, error) {
	diff, err := r.Repository.Diff(commit.ID.String(), DiffMaxFiles, DiffMaxFileLines, DiffMaxLineChars, git.DiffOptions{
		CommandOptions: git.CommandOptions{
			Envs: []string{"GIT_CONFIG_GLOBAL=/dev/null"},
		},
	})
	if err != nil {
		return nil, err
	}
	return toDiff(diff), nil
}

// Patch returns the patch for the given reference.
func (r *Repository) Patch(commit *Commit) (string, error) {
	diff, err := r.Diff(commit)
	if err != nil {
		return "", err
	}
	return diff.Patch(), err
}

// CountCommits returns the number of commits in the repository.
func (r *Repository) CountCommits(ref *Reference) (int64, error) {
	return r.RevListCount([]string{ref.Name().String()})
}

// CommitsByPage returns the commits for a given page and size.
func (r *Repository) CommitsByPage(ref *Reference, page, size int) (Commits, error) {
	cs, err := r.Repository.CommitsByPage(ref.Name().String(), page, size)
	if err != nil {
		return nil, err
	}
	commits := make(Commits, len(cs))
	copy(commits, cs)
	return commits, nil
}

// SymbolicRef returns or updates the symbolic reference for the given name.
// Both name and ref can be empty.
func (r *Repository) SymbolicRef(name, ref string, opts ...git.SymbolicRefOptions) (string, error) {
	var opt git.SymbolicRefOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	opt.Name = name
	opt.Ref = ref
	return r.Repository.SymbolicRef(opt)
}

// DefaultBranch returns the short branch name targeted by HEAD (or "" if unborn).
func (r *Repository) DefaultBranch() string {
	rn, err := r.SymbolicRef("HEAD", "")
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(rn), "refs/heads/")
}

// IsAncestor reports whether ancestor is an ancestor commit of descendant.
func (r *Repository) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = r.Path
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor: %w", err)
}

// ForEachRef returns a map of full refname -> object ID for refs matching prefix.
func (r *Repository) ForEachRef(ctx context.Context, prefix string) (map[string]string, error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname)"}
	if prefix != "" {
		args = append(args, prefix)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = r.Path
	cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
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
