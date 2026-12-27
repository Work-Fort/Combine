package policy

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"sync/atomic"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Reloader holds the policy of a HuJSON file and atomically replaces it when the
// file changes, or on explicit Reload() calls (such as on SIGHUP), without
// restarting the server.
type Reloader struct {
	file     domain.PolicyFile
	current  atomic.Pointer[Policy]
	mu       sync.Mutex
	lastHash [32]byte
}

// NewReloader loads file immediately (failing if missing or invalid) and follows
// its changes. It closes the file if it fails.
func NewReloader(ctx context.Context, file domain.PolicyFile) (*Reloader, error) {
	r := &Reloader{file: file}
	if err := r.Reload(); err != nil {
		file.Close()
		return nil, err
	}
	file.Follow(ctx, r.follow)
	return r, nil
}

// Current returns the active validated policy.
func (r *Reloader) Current() *Policy {
	if r == nil {
		return nil
	}
	return r.current.Load()
}

// Reload reads and parses the policy file, swapping it in atomically if valid
// and changed. On read or parse failure, the previous policy remains active.
func (r *Reloader) Reload() error {
	_, err := r.reloadChecked()
	return err
}

func (r *Reloader) reloadChecked() (bool, error) {
	data, err := r.file.Read()
	if err != nil {
		return false, fmt.Errorf("read policy %s: %w", r.file.Path(), err)
	}
	sum := sha256.Sum256(data)

	r.mu.Lock()
	defer r.mu.Unlock()

	if r.current.Load() != nil && sum == r.lastHash {
		return false, nil
	}
	pol, err := Parse(data)
	if err != nil {
		return false, fmt.Errorf("parse policy %s: %w", r.file.Path(), err)
	}
	r.current.Store(pol)
	r.lastHash = sum
	return true, nil
}

// follow loads the file after a change.
func (r *Reloader) follow() {
	changed, err := r.reloadChecked()
	if err != nil {
		log.Default().Warn("policy reload failed; keeping previous policy", "path", r.file.Path(), "err", err)
	} else if changed {
		log.Default().Info("policy reloaded", "path", r.file.Path())
	}
}

// Close stops following the file.
func (r *Reloader) Close() {
	if r != nil {
		r.file.Close()
	}
}
