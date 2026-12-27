// Package repofiles has the directories of repositories that are created and
// removed on behalf of others.
//
// A repository is prepared in RepoDir/.provisioning/<operation>/ and gets its name
// with one rename, so that no half-made one is ever at a name. No name leads
// there unless it guesses the ID of the operation and has a database record.
package repofiles

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/git"
	"github.com/Work-Fort/Combine/internal/infra/hooks"
	"github.com/Work-Fort/Combine/internal/infra/utils"
)

const (
	stagingDir = ".provisioning"
	retiredDir = "retired.git"
	// markerFile is in the directory of the repository and holds the ID of the
	// operation that made it.
	markerFile = "provisioning-operation"
)

// Files implements domain.RepoFiles.
type Files struct{ dataDir string }

var _ domain.RepoFiles = Files{}

// New returns the repositories in the directory "repos" of dataDir.
func New(dataDir string) Files { return Files{dataDir: dataDir} }

func (f Files) reposDir() string { return filepath.Join(f.dataDir, "repos") }

func (f Files) repo(name string) string {
	return filepath.Join(f.reposDir(), filepath.FromSlash(utils.SanitizeRepo(name))+".git")
}

func (f Files) operation(id string) (string, error) {
	if uuid.Validate(id) != nil {
		return "", fmt.Errorf("invalid operation ID %q", id)
	}
	return filepath.Join(f.reposDir(), stagingDir, id), nil
}

// Stage implements domain.RepoFiles.
func (f Files) Stage(ctx context.Context, operationID, description, refFormat string) (domain.StagedRepo, error) {
	dir, err := f.operation(operationID)
	if err != nil {
		return "", err
	}
	// Two calls for the same operation don't share one.
	attempt := "new-" + uuid.NewString()
	path := filepath.Join(dir, attempt+".git")
	err = func() error {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if _, err := git.InitWithRefFormat(ctx, path, true, refFormat); err != nil {
			return err
		}
		for name, content := range map[string]string{"description": description, markerFile: operationID + "\n"} {
			if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0o644); err != nil { //nolint:gosec // like git
				return err
			}
		}
		return hooks.GenerateHooksWithPaths(ctx, f.dataDir, stagingDir+"/"+operationID+"/"+attempt)
	}()
	if err != nil {
		return "", errors.Join(fmt.Errorf("prepare repository: %w", err), f.Discard(domain.StagedRepo(path)))
	}
	return domain.StagedRepo(path), nil
}

// Publish implements domain.RepoFiles.
func (f Files) Publish(staged domain.StagedRepo, name string) error {
	return move(string(staged), f.repo(name))
}

// move renames a directory. It never replaces anything.
func move(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return domain.ErrRepoExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// Discard implements domain.RepoFiles.
func (f Files) Discard(staged domain.StagedRepo) error {
	if err := os.RemoveAll(string(staged)); err != nil {
		return err
	}
	// Only if it is empty: another call may still work there.
	_ = os.Remove(filepath.Dir(string(staged)))
	return nil
}

// MadeBy implements domain.RepoFiles.
func (f Files) MadeBy(name string) (string, bool, error) {
	path := f.repo(name)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	} else if err != nil {
		return "", false, err
	}
	id, err := os.ReadFile(filepath.Join(path, markerFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", true, err
	}
	return strings.TrimSpace(string(id)), true, nil
}

// Withdraw implements domain.RepoFiles.
func (f Files) Withdraw(operationID, name string) error {
	dir, err := f.operation(operationID)
	if err != nil {
		return err
	}
	old := filepath.Join(dir, "old-"+uuid.NewString()+".git")
	if err := move(f.repo(name), old); err != nil {
		return err
	}
	return f.Discard(domain.StagedRepo(old))
}

// Retire implements domain.RepoFiles.
func (f Files) Retire(operationID, name string) error {
	dir, err := f.operation(operationID)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(f.repo(name)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return move(f.repo(name), filepath.Join(dir, retiredDir))
}

// Restore implements domain.RepoFiles.
func (f Files) Restore(operationID, name string) error {
	dir, err := f.operation(operationID)
	if err != nil {
		return err
	}
	retired := filepath.Join(dir, retiredDir)
	if _, err := os.Lstat(retired); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return move(retired, f.repo(name))
}

// Clean implements domain.RepoFiles.
func (f Files) Clean(operationID string) error {
	dir, err := f.operation(operationID)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Operations implements domain.RepoFiles.
func (f Files) Operations() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(f.reposDir(), stagingDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && uuid.Validate(e.Name()) == nil {
			ids = append(ids, e.Name())
		}
	}
	return ids, err
}

// HasRefs implements domain.RepoFiles.
func (f Files) HasRefs(ctx context.Context, name string) (bool, error) {
	return git.HasRefs(ctx, f.repo(name))
}

// SetDefaultBranch implements domain.RepoFiles.
func (f Files) SetDefaultBranch(ctx context.Context, name, branch string) error {
	return git.SetHead(ctx, f.repo(name), branch)
}
