// Package policyfile reads the policy file of a server, and notices its changes.
package policyfile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"charm.land/log/v2"
	"github.com/fsnotify/fsnotify"

	"github.com/Work-Fort/Combine/internal/domain"
)

const defaultDebounce = 100 * time.Millisecond

// File is a domain.PolicyFile. It watches the parent directory, so that atomic
// renames work.
type File struct {
	path     string
	baseName string
	watcher  *fsnotify.Watcher
	debounce time.Duration
	followed atomic.Bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	closed   atomic.Bool
}

var _ domain.PolicyFile = (*File)(nil)

// Watch starts to watch filePath. Changes are reported once Follow is called.
func Watch(filePath string, debounce time.Duration) (*File, error) {
	if debounce <= 0 {
		debounce = defaultDebounce
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("resolve policy path %s: %w", filePath, err)
	}

	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}
	if err := w.Add(filepath.Dir(absPath)); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("watch policy dir %s: %w", filepath.Dir(absPath), err)
	}
	return &File{
		path:     absPath,
		baseName: filepath.Base(absPath),
		watcher:  w,
		debounce: debounce,
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}, nil
}

// Path implements domain.PolicyFile.
func (r *File) Path() string { return r.path }

// Read implements domain.PolicyFile.
func (r *File) Read() ([]byte, error) { return os.ReadFile(r.path) }

// Follow implements domain.PolicyFile.
func (r *File) Follow(ctx context.Context, changed func()) {
	r.followed.Store(true)
	go r.watchLoop(ctx, changed)
}

func (r *File) watchLoop(ctx context.Context, changed func()) {
	defer close(r.doneCh)
	defer func() { _ = r.watcher.Close() }()

	var timer *time.Timer
	var timerC <-chan time.Time

	trigger := func() {
		if timer == nil {
			timer = time.NewTimer(r.debounce)
			timerC = timer.C
		} else {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(r.debounce)
		}
	}

	for {
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-r.stopCh:
			if timer != nil {
				timer.Stop()
			}
			return
		case ev, ok := <-r.watcher.Events:
			if !ok {
				return
			}
			if filepath.Base(ev.Name) != r.baseName {
				continue
			}
			if ev.Has(fsnotify.Write) || ev.Has(fsnotify.Create) || ev.Has(fsnotify.Rename) {
				trigger()
			}
		case err, ok := <-r.watcher.Errors:
			if !ok {
				return
			}
			log.Warn("policy watcher error", "path", r.path, "err", err)
		case <-timerC:
			timerC = nil
			timer = nil
			changed()
		}
	}
}

// Close implements domain.PolicyFile.
func (r *File) Close() {
	if !r.closed.CompareAndSwap(false, true) {
		return
	}
	close(r.stopCh)
	if r.followed.Load() {
		<-r.doneCh
		return
	}
	_ = r.watcher.Close()
}
