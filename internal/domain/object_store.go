package domain

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

var (
	// ErrObjectNotFound is returned when an object store has no object with a key.
	ErrObjectNotFound = errors.New("object not found")
	// ErrObjectPrecondition is returned when the condition of a request does not
	// hold: the object to create exists, or the object to copy is another one.
	// After a request whose answer was lost, the object that exists can be the
	// caller's own.
	ErrObjectPrecondition = errors.New("object precondition failed")
	// ErrObjectRange is returned when a range starts after the end of an object.
	ErrObjectRange = errors.New("object range not satisfiable")
	// ErrObjectSize is returned when a body isn't as long as announced.
	ErrObjectSize = errors.New("object has another size than announced")
	// ErrObjectStoreUnavailable is returned when a request may work later. It may
	// have had its effect all the same.
	ErrObjectStoreUnavailable = errors.New("object store unavailable")
	// ErrQuotaExceeded is returned when a reservation doesn't fit in the quota.
	ErrQuotaExceeded = errors.New("storage quota exceeded")
)

// PendingSegment is the part of a key that marks an unfinished upload. The store
// may delete such objects by itself after some time, so nothing that is published
// may have it in its key.
const PendingSegment = "pending"

// IsPendingKey reports whether the object with this key may expire.
func IsPendingKey(key string) bool {
	return slices.Contains(strings.Split(key, "/"), PendingSegment)
}

// ObjectStore keeps objects by key, as S3 and compatible services do. An object
// appears as a whole or not at all.
type ObjectStore interface {
	// PutObject stores what it reads from body. Size is the length of the body,
	// or -1 if it isn't known. If reading the body fails, nothing is stored.
	PutObject(ctx context.Context, key string, body io.Reader, size int64, opts PutObjectOptions) (ObjectInfo, error)
	GetObject(ctx context.Context, key string) (*StoredObject, error)
	// GetObjectRange returns up to length bytes from offset, fewer if the object
	// ends before. It returns ErrObjectRange if it ends at or before offset.
	GetObjectRange(ctx context.Context, key string, offset, length int64) (*StoredObject, error)
	HeadObject(ctx context.Context, key string) (ObjectInfo, error)
	// CopyObject copies an object inside the store, without reading it here.
	CopyObject(ctx context.Context, from, to string, opts CopyObjectOptions) (ObjectInfo, error)
	// DeleteObject succeeds if there is no such object.
	DeleteObject(ctx context.Context, key string) error
	// ListPrefix calls fn for the objects whose key starts with prefix, by key.
	// It stops at the first error of fn and returns it.
	ListPrefix(ctx context.Context, prefix string, fn func(ObjectInfo) error) error

	// PresignPut and PresignGet return a request that anyone can make until it
	// expires, without credentials.
	PresignPut(ctx context.Context, key string, opts PresignPutOptions) (*PresignedRequest, error)
	PresignGet(ctx context.Context, key string, opts PresignGetOptions) (*PresignedRequest, error)
}

// ObjectInfo describes a stored object.
type ObjectInfo struct {
	Key  string
	Size int64
	// ETag changes with the content. It is opaque, and no checksum of it.
	ETag string
	// ModifiedAt is zero if the store didn't say.
	ModifiedAt time.Time
}

// StoredObject is an object, or a range of it, that is being read. Its
// size is always that of the whole object.
type StoredObject struct {
	ObjectInfo
	Body io.ReadCloser
}

// PutObjectOptions are the options of ObjectStore.PutObject.
type PutObjectOptions struct {
	ContentType string
	// CreateOnly refuses to replace an object, with ErrObjectPrecondition.
	CreateOnly bool
}

// CopyObjectOptions are the options of ObjectStore.CopyObject.
type CopyObjectOptions struct {
	// SourceIfMatch is the ETag that the source must have, if set. Otherwise
	// the copy fails with ErrObjectPrecondition.
	SourceIfMatch string
}

// PresignPutOptions are the options of ObjectStore.PresignPut.
type PresignPutOptions struct {
	Expires time.Duration
	// Size is the only length that the store accepts.
	Size        int64
	ContentType string
	// SHA256 asks the store to check the content, if set. It is in hex. Not
	// every store does it.
	SHA256     string
	CreateOnly bool
}

// PresignGetOptions are the options of ObjectStore.PresignGet.
type PresignGetOptions struct {
	Expires time.Duration
	// ContentType and ContentDisposition replace the ones of the answer, if set.
	ContentType, ContentDisposition string
}

// PresignedRequest is a request that needs no credentials.
type PresignedRequest struct {
	Method, URL string
	// Headers must be sent exactly like this.
	Headers   map[string]string
	ExpiresAt time.Time
}

// QuotaStore sets storage aside before it is used. The caller chooses the ID of a
// reservation and records it first, so every call can be repeated after its answer
// was lost.
type QuotaStore interface {
	// Reserve raises what the reservation holds to total bytes, and creates it if
	// needed. It never lowers it. It returns ErrQuotaExceeded, and changes
	// nothing, if that doesn't fit next to everything used and reserved.
	Reserve(ctx context.Context, reservationID string, total int64) error
	// Commit turns the reservation into used bytes, and gives back the rest.
	// It does nothing if the reservation was committed before.
	Commit(ctx context.Context, reservationID string, used int64) error
	// Release gives back a reservation. It does nothing if the reservation is
	// unknown or was committed.
	Release(ctx context.Context, reservationID string) error
}

// NoQuota is the QuotaStore without a limit.
type NoQuota struct{}

var _ QuotaStore = NoQuota{}

// Reserve implements QuotaStore.
func (NoQuota) Reserve(context.Context, string, int64) error { return nil }

// Commit implements QuotaStore.
func (NoQuota) Commit(context.Context, string, int64) error { return nil }

// Release implements QuotaStore.
func (NoQuota) Release(context.Context, string) error { return nil }
