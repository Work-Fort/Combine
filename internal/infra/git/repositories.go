package git

import (
	"bufio"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Repositories is the domain.GitRepositories that keeps bare repositories below
// one directory.
type Repositories struct{ dir string }

var (
	_ domain.GitRepositories = (*Repositories)(nil)
	_ domain.GitRepository   = (*Repository)(nil)
)

// NewRepositories returns the repositories below dir.
func NewRepositories(dir string) *Repositories { return &Repositories{dir: dir} }

// Path returns where a repository is, which is always below the directory.
func (s *Repositories) Path(name string) string {
	return filepath.Join(s.dir, filepath.FromSlash(path.Clean("/" + name)[1:])+".git")
}

// Exists implements domain.GitRepositories.
func (s *Repositories) Exists(name string) (bool, error) {
	_, err := os.Stat(s.Path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Create implements domain.GitRepositories.
func (s *Repositories) Create(ctx context.Context, name, refFormat string) (domain.GitRepository, error) {
	r, err := InitWithRefFormat(ctx, s.Path(name), true, refFormat)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Open implements domain.GitRepositories.
func (s *Repositories) Open(name string) (domain.GitRepository, error) {
	r, err := Open(s.Path(name))
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Rename implements domain.GitRepositories.
func (s *Repositories) Rename(oldName, newName string) error {
	to := s.Path(newName)
	// Make sure the new repository parent directory exists.
	if err := os.MkdirAll(filepath.Dir(to), os.ModePerm); err != nil {
		return err
	}
	return os.Rename(s.Path(oldName), to)
}

// Remove implements domain.GitRepositories.
func (s *Repositories) Remove(name string) error { return os.RemoveAll(s.Path(name)) }

// SetDescription implements domain.GitRepositories.
func (s *Repositories) SetDescription(name, description string) error {
	return os.WriteFile(filepath.Join(s.Path(name), "description"), []byte(description), fs.ModePerm)
}

func (s *Repositories) lastModifiedPath(name string) string {
	return filepath.Join(s.Path(name), "info", "last-modified")
}

// LastModified implements domain.GitRepositories.
func (s *Repositories) LastModified(name string) (time.Time, error) {
	f, err := os.Open(s.lastModifiedPath(name))
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close() //nolint: errcheck
	line := bufio.NewScanner(f)
	line.Scan()
	if err := line.Err(); err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, line.Text())
}

// SetLastModified implements domain.GitRepositories.
func (s *Repositories) SetLastModified(name string, t time.Time) error {
	fp := s.lastModifiedPath(name)
	if err := os.MkdirAll(filepath.Dir(fp), os.ModePerm); err != nil {
		return err
	}
	return os.WriteFile(fp, []byte(t.Format(time.RFC3339)), os.ModePerm) //nolint:gosec
}

// Size implements domain.GitRepositories.
func (s *Repositories) Size(ctx context.Context, name string) (int64, error) {
	root := s.Path(name)
	var size int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var info fs.FileInfo
		if err == nil && d.Type().IsRegular() {
			info, err = d.Info()
		}
		if p != root && errors.Is(err, fs.ErrNotExist) {
			return nil // Git replaces files at any time.
		}
		if err == nil && info != nil {
			size += info.Size()
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return size, nil
}

// SetDefaultBranch makes HEAD name branch.
func (r *Repository) SetDefaultBranch(branch string) error {
	_, err := r.SymbolicRef(context.Background(), HEAD, RefsHeads+branch)
	return err
}

// LatestCommitTime returns the time of the newest commit of all branches.
func (r *Repository) LatestCommitTime() (time.Time, error) {
	out, err := r.gitOutput(context.Background(), nil, "for-each-ref", "--count=1", "--sort=-committerdate", "--format=%(committerdate:iso8601)")
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse("2006-01-02 15:04:05 -0700", out)
}

// MigrateRefs converts the refs to refFormat if needed.
func (r *Repository) MigrateRefs(ctx context.Context, refFormat string) (bool, error) {
	return MigrateRefs(ctx, r.Path, refFormat)
}

// ApplyThroughputConfig sets the options for serving many clients.
func (r *Repository) ApplyThroughputConfig(ctx context.Context) error {
	return ApplyThroughputConfig(ctx, r.Path)
}

// LFSURL returns the option lfs.url.
func (r *Repository) LFSURL() (string, error) {
	cfg, err := r.Config()
	if err != nil {
		return "", err
	}
	return cfg.Section("lfs").Option("url"), nil
}

// SetLFSURL sets the option lfs.url.
func (r *Repository) SetLFSURL(ctx context.Context, url string) error {
	return SetLocalConfig(ctx, r.Path, "lfs.url", url)
}
