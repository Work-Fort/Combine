package objectgit

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
)

// fileKind tells the files of a pack apart.
type fileKind uint8

const (
	packFile fileKind = iota
	idxFile
)

// fileID names one immutable file. Nothing that tells two files apart may be missing: the
// same range of two packs has different content.
type fileID struct {
	fort               string
	repoID, generation int64
	pack               string
	kind               fileKind
}

// rangeKey names a range of bytes of a file.
type rangeKey struct {
	fileID
	start, end int64
}

// rangeCache keeps the ranges that were used last. The ranges must not be changed.
type rangeCache struct {
	mu        sync.Mutex
	max, size int64
	order     *list.List // of *cachedRange, last used first
	ranges    map[rangeKey]*list.Element
}

type cachedRange struct {
	key  rangeKey
	data []byte
}

func newRangeCache(maxBytes int64) *rangeCache {
	return &rangeCache{max: maxBytes, order: list.New(), ranges: map[rangeKey]*list.Element{}}
}

func (c *rangeCache) get(key rangeKey) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.ranges[key]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*cachedRange).data, true
}

func (c *rangeCache) add(key rangeKey, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.ranges[key]; ok || int64(len(data)) > c.max {
		return
	}
	c.ranges[key] = c.order.PushFront(&cachedRange{key, data})
	for c.size += int64(len(data)); c.size > c.max; {
		el := c.order.Back()
		old := c.order.Remove(el).(*cachedRange)
		delete(c.ranges, old.key)
		c.size -= int64(len(old.data))
	}
}

// A file is an immutable object that is read in blocks through the cache.
type file struct {
	e   *Engine
	id  fileID
	key string
}

// block returns block number n. It is shorter than the others at the end of the file,
// and empty after it.
func (f *file) block(ctx context.Context, n int64) ([]byte, error) {
	size := f.e.limits.BlockBytes
	key := rangeKey{f.id, n * size, (n + 1) * size}
	if data, ok := f.e.cache.get(key); ok {
		return data, nil
	}
	var data []byte
	var err error
	// The store repeats requests by itself, but not when an answer breaks off.
	for range 3 {
		data, err = f.fetch(ctx, key.start, size)
		if err == nil || permanent(ctx, err) {
			break
		}
	}
	if errors.Is(err, domain.ErrObjectRange) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read git pack: %w", err)
	}
	f.e.cache.add(key, data)
	return data, nil
}

func (f *file) fetch(ctx context.Context, offset, length int64) ([]byte, error) {
	o, err := f.e.store.GetObjectRange(ctx, f.key, offset, length)
	if err != nil {
		return nil, err
	}
	defer o.Body.Close()
	want := min(length, o.Size-offset)
	if want < 0 {
		return nil, domain.ErrObjectRange
	}
	data := make([]byte, want)
	if _, err := io.ReadFull(o.Body, data); err != nil {
		return nil, fmt.Errorf("%w: answer breaks off: %w", domain.ErrObjectStoreUnavailable, err)
	}
	return data, nil
}

// readAt fills p, or returns io.ErrUnexpectedEOF if the file ends before.
func (f *file) readAt(ctx context.Context, p []byte, offset int64) error {
	r := f.reader(ctx, offset)
	_, err := io.ReadFull(r, p)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// reader reads on from an offset, and fetches blocks only as they're needed.
func (f *file) reader(ctx context.Context, offset int64) *fileReader {
	return &fileReader{ctx: ctx, f: f, offset: offset}
}

// fileReader has the context of the one call that it is made for. It is an io.ByteReader
// so that inflating doesn't read too far.
type fileReader struct {
	ctx    context.Context
	f      *file
	offset int64
	rest   []byte // of the block that has offset
}

func (r *fileReader) fill() error {
	if len(r.rest) > 0 {
		return nil
	}
	size := r.f.e.limits.BlockBytes
	block, err := r.f.block(r.ctx, r.offset/size)
	if err != nil {
		return err
	}
	if in := r.offset % size; in < int64(len(block)) {
		r.rest = block[in:]
		return nil
	}
	return io.EOF
}

func (r *fileReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.fill(); err != nil {
		return 0, err
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	r.offset += int64(n)
	return n, nil
}

func (r *fileReader) ReadByte() (byte, error) {
	if err := r.fill(); err != nil {
		return 0, err
	}
	b := r.rest[0]
	r.rest = r.rest[1:]
	r.offset++
	return b, nil
}
