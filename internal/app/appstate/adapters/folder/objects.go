package folder

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/app/appstate"
)

// objectPath is where a content is stored: in a folder for each user, and there in
// one for each first two digits of the SHA-256.
func (s *Folder) objectPath(object string) string {
	user, sha, _ := strings.Cut(object, "/")
	return filepath.Join(s.dir, objectsDir, user, sha[:2], sha)
}

// Has reports whether a content is really on disk.
func (s *Folder) Has(object string, size int64) (bool, error) {
	info, err := os.Stat(s.objectPath(object))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() == size, nil
}

// Size returns the size of a content on disk.
func (s *Folder) Size(object string) (int64, error) {
	info, err := os.Stat(s.objectPath(object))
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// Open opens a content.
func (s *Folder) Open(object string) (io.ReadSeekCloser, error) {
	f, err := os.Open(s.objectPath(object))
	if err != nil {
		return nil, err // not a nil file in an interface that is not nil
	}
	return f, nil
}

// Receive streams body to a new file outside of the contents.
func (s *Folder) Receive(sha string, body io.Reader) (_ string, err error) {
	f, err := os.CreateTemp(filepath.Join(s.dir, incompleteDir), sha[:12]+"-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if _, err := io.Copy(f, body); err != nil {
		return "", err
	}
	return f.Name(), f.Sync()
}

// Discard removes a received file.
func (s *Folder) Discard(temp string) error { return os.Remove(temp) }

// Keep moves a received file to its place in one step.
func (s *Folder) Keep(temp, object string) error {
	place := s.objectPath(object)
	// Not MkdirAll, which would create a missing storage folder too.
	prefix := filepath.Dir(place)
	user := filepath.Dir(prefix)
	for _, dir := range []string{filepath.Dir(user), user, prefix} {
		err := os.Mkdir(dir, 0o700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err == nil {
			err = syncDir(filepath.Dir(dir))
		}
		if err != nil {
			return err
		}
	}
	if err := os.Rename(temp, place); err != nil {
		return err
	}
	return syncDir(prefix)
}

// Remove deletes contents.
func (s *Folder) Remove(objects []string) error {
	dirs := make(map[string]bool)
	for _, object := range objects {
		place := s.objectPath(object)
		err := os.Remove(place)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dirs[filepath.Dir(place)] = true
	}
	for dir := range dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// RemoveStale removes what interrupted transfers left behind.
func (s *Folder) RemoveStale(age time.Duration) error {
	dir := filepath.Join(s.dir, incompleteDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		// A transfer in progress keeps writing, so its file is never this old.
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < age {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Objects returns the sizes of all stored contents, by <user folder>/<SHA-256>.
func (s *Folder) Objects() (map[string]int64, error) {
	files := make(map[string]int64)
	root := filepath.Join(s.dir, objectsDir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root && errors.Is(err, fs.ErrNotExist) {
			return fs.SkipAll
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 3 || !appstate.IsSHA256(parts[2]) || parts[1] != parts[2][:2] {
			return nil // not ours
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[parts[0]+"/"+parts[2]] = info.Size()
		return nil
	})
	return files, err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
