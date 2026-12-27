package storage

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/Work-Fort/Combine/internal/domain"
)

// LocalStorage is a storage implementation that stores objects on the local
// filesystem.
type LocalStorage struct {
	root string
}

var _ domain.LFSStorage = (*LocalStorage)(nil)

// LFS is the domain.LFSStorages that keeps files on the local filesystem.
type LFS struct {
	// Dir has a directory for each repository.
	Dir string
}

var _ domain.LFSStorages = LFS{}

// Repo implements domain.LFSStorages.
func (l LFS) Repo(repoID int64) domain.LFSStorage {
	return NewLocalStorage(filepath.Join(l.Dir, strconv.FormatInt(repoID, 10)))
}

// ErrInvalidName means that a name does not stay below the storage root.
var ErrInvalidName = errors.New("invalid object name")

// NewLocalStorage creates a new LocalStorage.
func NewLocalStorage(root string) *LocalStorage {
	return &LocalStorage{root: root}
}

// Delete implements domain.LFSStorage.
func (l *LocalStorage) Delete(name string) error {
	name, err := l.resolve(name)
	if err != nil {
		return err
	}
	return os.Remove(name)
}

// Open implements domain.LFSStorage.
func (l *LocalStorage) Open(name string) (domain.LFSFile, error) {
	name, err := l.resolve(name)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Stat implements domain.LFSStorage.
func (l *LocalStorage) Stat(name string) (fs.FileInfo, error) {
	name, err := l.resolve(name)
	if err != nil {
		return nil, err
	}
	return os.Stat(name)
}

// IsSameFile implements domain.LFSStorage.
func (l *LocalStorage) IsSameFile(name string, info fs.FileInfo) (bool, error) {
	now, err := l.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && os.SameFile(now, info), err
}

// Put implements domain.LFSStorage.
func (l *LocalStorage) Put(name string, r io.Reader) (int64, error) {
	name, err := l.resolve(name)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(name), os.ModePerm); err != nil {
		return 0, err
	}

	f, err := os.Create(name)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// Exists implements domain.LFSStorage.
func (l *LocalStorage) Exists(name string) (bool, error) {
	name, err := l.resolve(name)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(name)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// List implements domain.LFSStorage.
func (l *LocalStorage) List(dir string) ([]string, error) {
	dir, err := l.resolve(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		name, err := filepath.Rel(l.root, p)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(name))
		return nil
	})
	return names, err
}

// Rename implements domain.LFSStorage.
func (l *LocalStorage) Rename(oldName, newName string) error {
	oldName, err := l.resolve(oldName)
	if err != nil {
		return err
	}
	newName, err = l.resolve(newName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(newName), os.ModePerm); err != nil {
		return err
	}

	return os.Rename(oldName, newName)
}

// resolve returns the path of name on disk. Names can come from clients, so one
// that is absolute or leaves the root is refused.
func (l *LocalStorage) resolve(name string) (string, error) {
	local := filepath.FromSlash(name)
	if !filepath.IsLocal(local) {
		return "", ErrInvalidName
	}
	return filepath.Join(l.root, local), nil
}
