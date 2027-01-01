// Package sshkeys reads and makes the key files that SSH needs.
package sshkeys

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/keygen"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/pure/sshkey"
)

// EnsureClientKey makes the key that Combine uses as an SSH client, if there is
// no file at path.
func EnsureClientKey(path string) error { return ensure("client", path) }

// EnsureHostKey makes the host key, if there is no file at path. It also signs the
// tokens for Git LFS, so a server without SSH needs it too.
func EnsureHostKey(path string) error { return ensure("host", path) }

func ensure(name, path string) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if _, err := keygen.New(path, keygen.WithKeyType(keygen.Ed25519), keygen.WithWrite()); err != nil {
		return fmt.Errorf("%s ssh key: %w", name, err)
	}
	return nil
}

var _ domain.SSHUserCAs = (*UserCAs)(nil)

// UserCAs is the domain.SSHUserCAs that reads a file of public keys, again when
// the file changes.
type UserCAs struct {
	path    string
	mu      sync.RWMutex
	keys    []domain.AuthorizedKey
	modTime time.Time
	size    int64
}

// NewUserCAs reads the keys of the file at path.
func NewUserCAs(path string) (*UserCAs, error) {
	r := &UserCAs{path: path}
	if err := r.reloadLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

// Keys implements domain.SSHUserCAs. If the file can't be read any more, the last
// good keys stay in use.
func (r *UserCAs) Keys() ([]domain.AuthorizedKey, error) {
	st, err := os.Stat(r.path)
	if err != nil {
		r.mu.RLock()
		keys := r.keys
		r.mu.RUnlock()
		if len(keys) > 0 {
			return keys, nil
		}
		return nil, err
	}

	r.mu.RLock()
	unchanged := len(r.keys) > 0 && st.ModTime().Equal(r.modTime) && st.Size() == r.size
	keys := r.keys
	r.mu.RUnlock()
	if unchanged {
		return keys, nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.reloadLocked(); err != nil {
		if len(r.keys) > 0 {
			return r.keys, nil
		}
		return nil, err
	}
	return r.keys, nil
}

func (r *UserCAs) reloadLocked() error {
	st, err := os.Stat(r.path)
	if err != nil {
		return fmt.Errorf("stat ssh user CA %s: %w", r.path, err)
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return fmt.Errorf("read ssh user CA %s: %w", r.path, err)
	}
	var keys []domain.AuthorizedKey
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pk, _, err := sshkey.Parse(line)
		if err != nil {
			return fmt.Errorf("parse ssh user CA line in %s: %w", r.path, err)
		}
		keys = append(keys, pk)
	}
	if len(keys) == 0 {
		return fmt.Errorf("no valid CA keys in %s", r.path)
	}
	r.keys = keys
	r.modTime = st.ModTime()
	r.size = st.Size()
	return nil
}
