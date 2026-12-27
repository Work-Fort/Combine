package credentials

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
)

// Change is a tracked change: something that must not come back when the
// database is restored. The mark holds it before the database changes.
type Change struct {
	ID   string     `json:"id"`
	Kind ChangeKind `json:"kind"`
	// Credential is what loses something. Empty for a recovery.
	Credential string `json:"credential,omitempty"`
	// Actions and Repositories are taken away by a narrowing.
	Actions      []string `json:"actions,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
	// Operation claims the credential.
	Operation string `json:"operation,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Generation is the new one of a recovery.
	Generation int64 `json:"generation,omitempty"`
}

// ChangeKind is what a tracked change does.
type ChangeKind string

// Kinds of tracked changes.
const (
	ChangeEnd      ChangeKind = "end"
	ChangeNarrow   ChangeKind = "narrow"
	ChangeClaim    ChangeKind = "claim"
	ChangeRecovery ChangeKind = "recovery"
)

// MarkState is the content of the freshness mark.
type MarkState struct {
	Generation int64   `json:"generation"`
	Current    string  `json:"current"`
	Pending    *Change `json:"pending,omitempty"`
}

// Mark is the small record outside everything that a restore brings back. Only
// its holder may call it.
type Mark interface {
	// ID stays the same for the same mark, also after a restart.
	ID() string
	// Read returns ErrNoMark if none was made yet.
	Read() (MarkState, error)
	// Write replaces the content. It is durable when Write returns.
	Write(MarkState) error
	// Close gives the mark up.
	Close() error
}

// Mark errors.
var (
	ErrNoMark   = errors.New("there is no freshness mark")
	ErrMarkHeld = errors.New("another process holds the freshness mark")
)

// FileMark is a mark in a file. The lock is on a file of its own, which is never
// replaced: renaming gives the mark a new inode each time.
type FileMark struct {
	path string
	lock *os.File
	id   string
}

// OpenFileMark takes the lock of the mark at path. The folder must exist. It
// returns ErrMarkHeld if another process has it.
func OpenFileMark(path string) (_ *FileMark, err error) {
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
			return nil, ErrMarkHeld
		}
		return nil, fmt.Errorf("lock the freshness mark: %w", err)
	}
	m := &FileMark{path: path, lock: lock}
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

// ID implements Mark.
func (m *FileMark) ID() string { return m.id }

// held checks that the lock file in the folder is still the locked one.
func (m *FileMark) held() error {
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

// Read implements Mark.
func (m *FileMark) Read() (MarkState, error) {
	var s MarkState
	if err := m.held(); err != nil {
		return s, err
	}
	data, err := os.ReadFile(m.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, ErrNoMark
	}
	if err != nil {
		return s, err
	}
	if json.Unmarshal(data, &s) != nil || s.Generation < 0 || (s.Current == "" && s.Pending == nil) || (s.Pending != nil && s.Pending.ID == "") {
		return MarkState{}, errMarkDamaged
	}
	return s, nil
}

var errMarkDamaged = errors.New("the freshness mark is damaged")

// Write implements Mark.
func (m *FileMark) Write(s MarkState) error {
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

// Close implements Mark.
func (m *FileMark) Close() error { return m.lock.Close() }

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
