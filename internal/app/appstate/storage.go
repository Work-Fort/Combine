package appstate

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"charm.land/log/v2"
)

const (
	// incompleteDir holds uploads in progress. It is inside the storage folder,
	// which can be a volume of its own, because a file can only be moved in one
	// step within a filesystem.
	incompleteDir = "incomplete"
	// objectsDir holds the contents, in a folder for each user.
	objectsDir = "objects"
	// storageRecheck limits how often the folder is tested, since anyone may ask
	// for the health report.
	storageRecheck = 5 * time.Second
)

// storage is the folder with the contents of app state.
type storage struct {
	dir     string
	recheck time.Duration
	logger  *log.Logger

	mu      sync.Mutex
	checked time.Time
	last    string
}

// problem says why the folder cannot be used, or returns "". It logs changes.
func (s *storage) problem() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.checked.IsZero() && time.Since(s.checked) < s.recheck {
		return s.last
	}
	msg, err := s.test()
	switch {
	case msg != "" && msg != s.last:
		s.logger.Error(msg+"; new app state is refused until this is fixed", "path", s.dir, "err", err)
	case msg == "" && s.last != "":
		s.logger.Info("the app state folder works again", "path", s.dir)
	}
	s.checked, s.last = time.Now(), msg
	return msg
}

// test moves a file from the folder for uploads to its place, as a write does.
func (s *storage) test() (string, error) {
	const missing, unwritable = "the app state folder is missing", "the app state folder is not writable"
	info, err := os.Stat(s.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missing, err
	case err != nil:
		return unwritable, err
	case !info.IsDir():
		return "the app state folder is not a folder", nil
	}
	incomplete := filepath.Join(s.dir, incompleteDir)
	if err := os.Mkdir(incomplete, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return unwritable, err
	}
	f, err := os.CreateTemp(incomplete, "check-*")
	if err != nil {
		return unwritable, err
	}
	name := f.Name()
	defer os.Remove(name) //nolint: errcheck // gone after the move
	_, err = f.WriteString("ok")
	if err = errors.Join(err, f.Close()); err != nil {
		return unwritable, err
	}
	moved := filepath.Join(s.dir, "."+filepath.Base(name))
	if err := os.Rename(name, moved); err != nil {
		return unwritable, err
	}
	if err := os.Remove(moved); err != nil {
		return unwritable, err
	}
	return "", nil
}
