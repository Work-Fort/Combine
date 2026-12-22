package appstate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// objectPath is where a content of a user is stored.
func (s *storage) objectPath(userID, sha string) string {
	return s.objectIn(userFolder(userID), sha)
}

func (s *storage) objectIn(folder, sha string) string {
	return filepath.Join(s.dir, objectsDir, folder, sha[:2], sha)
}

// userFolder is the hash of a user ID, which can have any characters.
func userFolder(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return hex.EncodeToString(sum[:])
}

// has reports whether a content is really on disk.
func (s *storage) has(userID, sha string, size int64) (bool, error) {
	info, err := os.Stat(s.objectPath(userID, sha))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() == size, nil
}

// receive streams body to a new file outside of the user's contents, and verifies
// it. The caller moves or removes the file.
func (s *storage) receive(sha string, size int64, body io.Reader) (_ string, err error) {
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

	// One byte more than declared is enough to see that there is too much.
	source := &sourceReader{r: io.LimitReader(body, size+1)}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), source)
	if source.err != nil {
		return "", hashMismatch("the body was cut off after %d of %d bytes", n, size)
	}
	if err != nil {
		return "", err
	}
	if n != size {
		return "", hashMismatch("the body does not have the declared %d bytes", size)
	}
	if hex.EncodeToString(hash.Sum(nil)) != sha {
		return "", hashMismatch("the body does not have the declared SHA-256")
	}
	return f.Name(), f.Sync()
}

// sourceReader keeps the error of reading r, to tell a client that broke off
// from a full disk.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

// keep moves a received file to its place, an objectPath, in one step.
func (s *storage) keep(temp, object string) error {
	// Not MkdirAll, which would create a missing storage folder too.
	prefix := filepath.Dir(object)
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
	if err := os.Rename(temp, object); err != nil {
		return err
	}
	return syncDir(prefix)
}

func (s *storage) remove(userID string, shas []string) error {
	dirs := make(map[string]bool)
	for _, sha := range shas {
		object := s.objectPath(userID, sha)
		err := os.Remove(object)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dirs[filepath.Dir(object)] = true
	}
	for dir := range dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// removeStale removes what interrupted transfers left behind.
func (s *storage) removeStale() error {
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
		if err != nil || time.Since(info.ModTime()) < writeTTL {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// alone waits until no other request receives the same file, so that repeated
// requests cannot fill the disk. The caller must call done.
func (m *Module) alone(ctx context.Context, key string) (done func(), err error) {
	for {
		m.mu.Lock()
		busy, ok := m.receiving[key]
		if !ok {
			mine := make(chan struct{})
			m.receiving[key] = mine
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				delete(m.receiving, key)
				close(mine)
			}, nil
		}
		m.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
