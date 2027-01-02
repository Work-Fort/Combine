// Package objectgit reads and writes Git packs in object storage. It needs no Git
// program and no disk, and never has a whole repository or pack in memory.
package objectgit

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Limits protect the process from Git data that is made to exhaust it. 0 means no
// limit, except for the sizes.
type Limits struct {
	// MaxMemoryBytes is for the Git objects and lists of objects that all requests
	// together have in memory, without the cache. A request waits for memory before it
	// starts, but one that needs more later fails with domain.ErrGitBusy, so that
	// requests never wait for each other.
	MaxMemoryBytes int64
	// MaxPackBytes is for one received pack as it is sent.
	MaxPackBytes int64
	// MaxInflatedBytes is for all objects of one received pack, without compression
	// and deltas. It is also the limit for a single object that is read.
	MaxInflatedBytes int64
	// MaxObjects is for one received pack.
	MaxObjects int64
	// MaxDeltaDepth is how many deltas an object may be made of.
	MaxDeltaDepth int

	// CacheBytes is for the ranges of packs and indexes that stay in memory.
	CacheBytes int64
	// BlockBytes is how much is read from the store at a time. It should be much
	// smaller than CacheBytes.
	BlockBytes int64
	// UploadBytes is what the object store has in memory during an upload. Every
	// received pack is charged for it.
	UploadBytes int64
	// QuotaStepBytes is how much quota is reserved at a time.
	QuotaStepBytes int64
}

// DefaultLimits suit a server with some memory to spare. They allow every pack that Git
// writes, within the memory: its own limit for deltas is 4095.
func DefaultLimits() Limits {
	return Limits{
		MaxMemoryBytes:   512 << 20,
		MaxInflatedBytes: 16 << 30,
		MaxObjects:       5_000_000,
		MaxDeltaDepth:    4095,
		CacheBytes:       32 << 20,
		BlockBytes:       256 << 10,
		UploadBytes:      8 << 20,
		QuotaStepBytes:   8 << 20,
	}
}

// Engine has what all repositories of a Fort share: the cache and the limits.
type Engine struct {
	store  domain.ObjectStore
	quota  domain.QuotaStore
	prefix string
	limits Limits
	cache  *rangeCache
	memory *memoryPool // nil without a limit
}

// New returns an engine whose published packs have keys that start with fortPrefix, which
// may be empty.
func New(store domain.ObjectStore, quota domain.QuotaStore, fortPrefix string, limits Limits) (*Engine, error) {
	if domain.IsPendingKey(fortPrefix) {
		return nil, fmt.Errorf("object storage prefix %q would expire", fortPrefix)
	}
	defaults := DefaultLimits()
	for _, size := range []struct{ value, unset *int64 }{
		{&limits.CacheBytes, &defaults.CacheBytes},
		{&limits.BlockBytes, &defaults.BlockBytes},
		{&limits.UploadBytes, &defaults.UploadBytes},
		{&limits.QuotaStepBytes, &defaults.QuotaStepBytes},
	} {
		if *size.value <= 0 {
			*size.value = *size.unset
		}
	}
	e := &Engine{store: store, quota: quota, prefix: fortPrefix, limits: limits, cache: newRangeCache(limits.CacheBytes)}
	if limits.MaxMemoryBytes > 0 {
		e.memory = &memoryPool{max: limits.MaxMemoryBytes}
	}
	return e, nil
}

// PackKeys returns the keys of a published pack and its index.
func (e *Engine) PackKeys(repoID, generation int64, packID string) (pack, idx string) {
	base := path.Join(e.prefix, "git", strconv.FormatInt(repoID, 10), strconv.FormatInt(generation, 10), packID)
	return base + ".pack", base + ".idx"
}

func (e *Engine) checkInflated(n int64) error {
	if n < 0 || e.limits.MaxInflatedBytes > 0 && n > e.limits.MaxInflatedBytes {
		return fmt.Errorf("%w: more than %d bytes inflated", domain.ErrGitLimit, e.limits.MaxInflatedBytes)
	}
	return nil
}

func (e *Engine) checkDepth(n int) error {
	if e.limits.MaxDeltaDepth > 0 && n > e.limits.MaxDeltaDepth {
		return fmt.Errorf("%w: more than %d deltas in a row", domain.ErrGitLimit, e.limits.MaxDeltaDepth)
	}
	return nil
}

// A lease is the memory that one request may use. It isn't safe for concurrent use.
type lease struct {
	e    *Engine
	held int64
}

// acquire waits until n bytes are free. The caller must not have a lease yet.
func (e *Engine) acquire(ctx context.Context, n int64) (*lease, error) {
	if e.memory != nil {
		if n > e.limits.MaxMemoryBytes {
			return nil, e.tooLarge(n)
		}
		if err := e.memory.acquire(ctx, n); err != nil {
			return nil, err
		}
	}
	return &lease{e: e, held: n}, nil
}

func (e *Engine) tooLarge(n int64) error {
	return fmt.Errorf("%w: needs %d bytes of memory, of %d", domain.ErrGitLimit, n, e.limits.MaxMemoryBytes)
}

// grow adds n bytes, without waiting.
func (l *lease) grow(n int64) error {
	if l.e.memory != nil {
		if n > l.e.limits.MaxMemoryBytes-l.held {
			return l.e.tooLarge(l.held + n)
		}
		if !l.e.memory.tryAcquire(n) {
			return domain.ErrGitBusy
		}
	}
	l.held += n
	return nil
}

// shrink gives n bytes back.
func (l *lease) shrink(n int64) {
	if l.e.memory != nil {
		l.e.memory.release(n)
	}
	l.held -= n
}

// release gives everything back. It can be repeated.
func (l *lease) release() { l.shrink(l.held) }

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{domain.ErrGitPackInvalid}, args...)...)
}

// permanent reports whether repeating a read can't help.
func permanent(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, domain.ErrObjectNotFound) || errors.Is(err, domain.ErrObjectRange)
}
