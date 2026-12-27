package credfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Mark is a freshness mark in a file. The lock is on a file of its own, which is never
// replaced: renaming gives the mark a new inode each time.
type Mark struct {
	path string
	lock *os.File
	id   string
}

// openMark takes the lock of the mark at path. The folder must exist. It
// returns domain.ErrCredentialMarkHeld if another process has it.
func openMark(path string) (_ *Mark, err error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = lock.Close()
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, domain.ErrCredentialMarkHeld
		}
		return nil, fmt.Errorf("lock the freshness mark: %w", err)
	}
	m := &Mark{path: path, lock: lock}
	data, err := io.ReadAll(io.LimitReader(lock, 100))
	if err != nil {
		return nil, err
	}
	if id, err := uuid.ParseBytes(data); err == nil {
		m.id = id.String()
		return m, nil
	}
	m.id = uuid.NewString()
	if err := lock.Truncate(0); err != nil {
		return nil, err
	}
	if _, err := lock.WriteAt([]byte(m.id), 0); err != nil {
		return nil, err
	}
	return m, errors.Join(lock.Sync(), syncDir(filepath.Dir(path)))
}

// ID implements domain.CredentialMark.
func (m *Mark) ID() string { return m.id }

// held checks that the lock file in the folder is still the locked one.
func (m *Mark) held() error {
	mine, err := m.lock.Stat()
	if err != nil {
		return err
	}
	there, err := os.Lstat(m.path + ".lock")
	if err != nil {
		return err
	}
	if !os.SameFile(mine, there) {
		return errors.New("the lock file of the freshness mark was replaced")
	}
	return nil
}

// Read implements domain.CredentialMark.
func (m *Mark) Read() (s domain.CredentialMarkState, err error) {
	defer func() { err = pathless(err) }()
	if err := m.held(); err != nil {
		return s, err
	}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, domain.ErrNoCredentialMark
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil || s.Generation < 0 || (s.Current == "" && s.Pending == nil) || (s.Pending != nil && s.Pending.ID == "") {
		return domain.CredentialMarkState{}, domain.ErrCredentialMarkDamaged
	}
	return s, nil
}

// Write implements domain.CredentialMark.
func (m *Mark) Write(s domain.CredentialMarkState) (err error) {
	defer func() { err = pathless(err) }()
	if err := m.held(); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := m.path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.path); err != nil {
		return err
	}
	// Before the next step, or a crash could bring the old mark back.
	return syncDir(filepath.Dir(m.path))
}

// Close implements domain.CredentialMark.
func (m *Mark) Close() error { return pathless(m.lock.Close()) }

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
