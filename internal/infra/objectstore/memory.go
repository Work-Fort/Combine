package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Op is a kind of request to a Memory.
type Op string

// The requests that a Memory can fail.
const (
	OpPut    Op = "put"
	OpGet    Op = "get"
	OpHead   Op = "head"
	OpCopy   Op = "copy"
	OpDelete Op = "delete"
	OpList   Op = "list"
)

// Fault is what goes wrong with a request.
type Fault struct {
	// Before is returned without doing anything.
	Before error
	// Lost is returned after the request had its effect, like an answer that
	// never arrives.
	Lost error
}

// Memory is an object store in memory, for tests. The same calls always give the same
// results, apart from times.
type Memory struct {
	// OnRequest decides what goes wrong, if set. It must be set before the first
	// request. For a copy it gets the key of the new object.
	OnRequest func(op Op, key string) Fault

	mu      sync.Mutex
	objects map[string]memoryObject
}

type memoryObject struct {
	data []byte
	info domain.ObjectInfo
}

var _ domain.ObjectStore = (*Memory)(nil)

// NewMemory returns an empty store.
func NewMemory() *Memory { return &Memory{objects: map[string]memoryObject{}} }

// ExpirePending deletes the unfinished uploads, as the lifecycle rule of a bucket does.
func (m *Memory) ExpirePending() {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.objects, func(key string, _ memoryObject) bool { return domain.IsPendingKey(key) })
}

// do runs fn under the lock, unless the request is to fail.
func (m *Memory) do(ctx context.Context, op Op, key string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var fault Fault
	if m.OnRequest != nil {
		fault = m.OnRequest(op, key)
	}
	if fault.Before != nil {
		return fmt.Errorf("%s %s: %w", op, key, fault.Before)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := fn(); err != nil {
		return fmt.Errorf("%s %s: %w", op, key, err)
	}
	if fault.Lost != nil {
		return fmt.Errorf("%s %s: %w", op, key, fault.Lost)
	}
	return nil
}

func (m *Memory) store(key string, data []byte) domain.ObjectInfo {
	sum := sha256.Sum256(data)
	info := domain.ObjectInfo{Key: key, Size: int64(len(data)), ETag: `"` + hex.EncodeToString(sum[:16]) + `"`, ModifiedAt: time.Now().UTC()}
	m.objects[key] = memoryObject{data, info}
	return info
}

// PutObject implements domain.ObjectStore.
func (m *Memory) PutObject(ctx context.Context, key string, body io.Reader, size int64, opts domain.PutObjectOptions) (info domain.ObjectInfo, err error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return info, err
	}
	if size >= 0 && int64(len(data)) != size {
		return info, domain.ErrObjectSize
	}
	err = m.do(ctx, OpPut, key, func() error {
		if _, exists := m.objects[key]; exists && opts.CreateOnly {
			return domain.ErrObjectPrecondition
		}
		info = m.store(key, data)
		return nil
	})
	return info, err
}

// GetObject implements domain.ObjectStore.
func (m *Memory) GetObject(ctx context.Context, key string) (*domain.StoredObject, error) {
	return m.get(ctx, key, 0, -1)
}

// GetObjectRange implements domain.ObjectStore.
func (m *Memory) GetObjectRange(ctx context.Context, key string, offset, length int64) (*domain.StoredObject, error) {
	if offset < 0 || length <= 0 {
		return nil, domain.ErrObjectRange
	}
	return m.get(ctx, key, offset, length)
}

func (m *Memory) get(ctx context.Context, key string, offset, length int64) (*domain.StoredObject, error) {
	var found *domain.StoredObject
	err := m.do(ctx, OpGet, key, func() error {
		o, ok := m.objects[key]
		if !ok {
			return domain.ErrObjectNotFound
		}
		data := o.data
		if length >= 0 {
			if offset >= int64(len(data)) {
				return domain.ErrObjectRange
			}
			data = data[offset:]
			data = data[:min(length, int64(len(data)))]
		}
		found = &domain.StoredObject{ObjectInfo: o.info, Body: io.NopCloser(bytes.NewReader(data))}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// HeadObject implements domain.ObjectStore.
func (m *Memory) HeadObject(ctx context.Context, key string) (info domain.ObjectInfo, err error) {
	err = m.do(ctx, OpHead, key, func() error {
		o, ok := m.objects[key]
		if !ok {
			return domain.ErrObjectNotFound
		}
		info = o.info
		return nil
	})
	return info, err
}

// CopyObject implements domain.ObjectStore.
func (m *Memory) CopyObject(ctx context.Context, from, to string, opts domain.CopyObjectOptions) (info domain.ObjectInfo, err error) {
	err = m.do(ctx, OpCopy, to, func() error {
		o, ok := m.objects[from]
		if !ok {
			return domain.ErrObjectNotFound
		}
		if opts.SourceIfMatch != "" && opts.SourceIfMatch != o.info.ETag {
			return domain.ErrObjectPrecondition
		}
		info = m.store(to, o.data)
		return nil
	})
	return info, err
}

// DeleteObject implements domain.ObjectStore.
func (m *Memory) DeleteObject(ctx context.Context, key string) error {
	return m.do(ctx, OpDelete, key, func() error {
		delete(m.objects, key)
		return nil
	})
}

// ListPrefix implements domain.ObjectStore.
func (m *Memory) ListPrefix(ctx context.Context, prefix string, fn func(domain.ObjectInfo) error) error {
	var found []domain.ObjectInfo
	if err := m.do(ctx, OpList, prefix, func() error {
		for _, key := range slices.Sorted(maps.Keys(m.objects)) {
			if strings.HasPrefix(key, prefix) {
				found = append(found, m.objects[key].info)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, info := range found {
		if err := fn(info); err != nil {
			return err
		}
	}
	return nil
}

// PresignPut implements domain.ObjectStore. Nothing serves the URL.
func (m *Memory) PresignPut(_ context.Context, key string, opts domain.PresignPutOptions) (*domain.PresignedRequest, error) {
	headers := map[string]string{"Content-Length": fmt.Sprint(opts.Size)}
	if opts.ContentType != "" {
		headers["Content-Type"] = opts.ContentType
	}
	if opts.CreateOnly {
		headers["If-None-Match"] = "*"
	}
	return &domain.PresignedRequest{Method: http.MethodPut, URL: memoryURL(key), Headers: headers, ExpiresAt: time.Now().Add(opts.Expires)}, nil
}

// PresignGet implements domain.ObjectStore. Nothing serves the URL.
func (m *Memory) PresignGet(_ context.Context, key string, opts domain.PresignGetOptions) (*domain.PresignedRequest, error) {
	return &domain.PresignedRequest{Method: http.MethodGet, URL: memoryURL(key), Headers: map[string]string{}, ExpiresAt: time.Now().Add(opts.Expires)}, nil
}

func memoryURL(key string) string {
	return (&url.URL{Scheme: "memory", Host: "store", Path: "/" + key}).String()
}

// Quota is a domain.QuotaStore in memory, for tests and single processes that need no
// more: it forgets everything when the process ends.
type Quota struct {
	mu        sync.Mutex
	limit     int64
	used      int64
	reserved  map[string]int64
	committed map[string]bool
}

var _ domain.QuotaStore = (*Quota)(nil)

// NewQuota returns a quota of limit bytes, none of which are used.
func NewQuota(limit int64) *Quota {
	return &Quota{limit: limit, reserved: map[string]int64{}, committed: map[string]bool{}}
}

// Usage returns the used and the reserved bytes.
func (q *Quota) Usage() (used, reserved int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.used, q.sum()
}

func (q *Quota) sum() (n int64) {
	for _, r := range q.reserved {
		n += r
	}
	return n
}

// Reserve implements domain.QuotaStore.
func (q *Quota) Reserve(_ context.Context, id string, total int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	more := total - q.reserved[id]
	if q.committed[id] || more <= 0 {
		return nil
	}
	if more > q.limit-q.used-q.sum() {
		return domain.ErrQuotaExceeded
	}
	q.reserved[id] = total
	return nil
}

// Commit implements domain.QuotaStore.
func (q *Quota) Commit(_ context.Context, id string, used int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.committed[id] {
		q.committed[id] = true
		q.used += used
		delete(q.reserved, id)
	}
	return nil
}

// Release implements domain.QuotaStore.
func (q *Quota) Release(_ context.Context, id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.reserved, id)
	return nil
}
