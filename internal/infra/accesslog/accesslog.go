// Package accesslog records who reads and writes repositories: one log line and
// one count for each Git and LFS operation. It never gets tokens, headers or
// content.
package accesslog

import (
	"context"
	"strings"
	"unicode"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Transports.
const (
	HTTP = "http"
	SSH  = "ssh"
)

// Operations. They are metric labels, so the list is fixed.
const (
	Fetch     = "fetch"
	FetchRefs = "fetch-refs"
	Push      = "push"
	PushRefs  = "push-refs"
	Archive   = "archive"
	// ReadFile is a request of the dumb HTTP protocol, which reads the files of a
	// repository one by one.
	ReadFile = "read-file"

	// Batch is a batch request that was refused before it was read.
	Batch         = "lfs-batch"
	BatchDownload = "lfs-batch-download"
	BatchUpload   = "lfs-batch-upload"
	Download      = "lfs-download"
	Upload        = "lfs-upload"
	Verify        = "lfs-verify"
	ListLocks     = "lfs-list-locks"
	Lock          = "lfs-lock"
	Unlock        = "lfs-unlock"

	// The SSH commands without a suffix name no known direction.
	Authenticate         = "lfs-authenticate"
	AuthenticateDownload = "lfs-authenticate-download"
	AuthenticateUpload   = "lfs-authenticate-upload"
	Transfer             = "lfs-transfer"
	TransferDownload     = "lfs-transfer-download"
	TransferUpload       = "lfs-transfer-upload"
)

// Result is how an operation ended.
type Result string

// Results.
const (
	OK      Result = "ok"
	Refused Result = "refused"
	Error   Result = "error"
)

// Reason is why an object ID was refused.
type Reason string

// Reasons.
const (
	// Invalid IDs are not SHA-256 hashes.
	Invalid Reason = "invalid"
	// NotFound IDs name no object of the repository.
	NotFound Reason = "not_found"
	// Mismatch means that the size or content does not belong to the ID.
	Mismatch Reason = "mismatch"
	// Forbidden is an upload in a session that was opened for download.
	Forbidden Reason = "forbidden"
)

const (
	// maxRefusedIDs is how many refused IDs one line names.
	maxRefusedIDs = 20
	// maxValue is how many characters of a value from the client are logged. It
	// fits a SHA-256 hash.
	maxValue = 200
)

var (
	operations = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "access",
		Name:      "operations_total",
		Help:      "Git and LFS operations by transport, operation and result",
	}, []string{"transport", "operation", "result"})

	refusedObjects = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "access",
		Name:      "refused_objects_total",
		Help:      "LFS object IDs that were refused, by reason",
	}, []string{"reason"})
)

// Entry describes one operation. Its methods do nothing on a nil Entry.
type Entry struct {
	Transport string
	// Client is the address of the peer.
	Client string
	// Operation is one of the constants. An entry without one is not recorded.
	Operation string
	Repo      string
	// User is empty for anonymous callers.
	User string
	// Key is the fingerprint of an SSH key that belongs to no user.
	Key string

	failed     bool
	lfs        bool
	objects    int
	refused    int
	refusedIDs []string
}

type contextKey struct{}

// WithContext returns a context that carries the entry.
func WithContext(ctx context.Context, e *Entry) context.Context {
	return context.WithValue(ctx, contextKey{}, e)
}

// FromContext returns the entry of the current operation, or nil.
func FromContext(ctx context.Context) *Entry {
	e, _ := ctx.Value(contextKey{}).(*Entry)
	return e
}

// SetOperation names the operation once it is known.
func (e *Entry) SetOperation(operation string) {
	if e != nil {
		e.Operation = operation
	}
}

// SetUser names the caller.
func (e *Entry) SetUser(username string) {
	if e != nil {
		e.User = username
	}
}

// Fail marks an operation that broke after its answer had started.
func (e *Entry) Fail() {
	if e != nil {
		e.failed = true
	}
}

// AddObjects counts LFS objects that the caller asked for.
func (e *Entry) AddObjects(n int) {
	if e == nil {
		return
	}
	e.lfs = true
	e.objects += n
}

// RefuseObject records a refused object ID. AddObjects counts it as well.
func (e *Entry) RefuseObject(oid string, reason Reason) {
	if e == nil {
		return
	}
	refusedObjects.WithLabelValues(string(reason)).Inc()
	e.lfs = true
	e.refused++
	if len(e.refusedIDs) < maxRefusedIDs {
		e.refusedIDs = append(e.refusedIDs, clean(oid))
	}
}

// Record writes the line and counts the operation. An operation that ran, but
// whose objects were all refused, counts as refused.
func (e *Entry) Record(logger *log.Logger, result Result) {
	if e == nil || e.Operation == "" {
		return
	}
	switch {
	case e.failed:
		result = Error
	case result == OK && e.refused > 0 && e.refused >= e.objects:
		result = Refused
	}
	operations.WithLabelValues(e.Transport, e.Operation, string(result)).Inc()

	fields := []any{
		"user", clean(e.User),
		"repo", clean(e.Repo),
		"operation", e.Operation,
		"result", string(result),
		"transport", e.Transport,
		"client", e.Client,
	}
	if e.Key != "" {
		fields = append(fields, "key", e.Key)
	}
	if e.lfs {
		fields = append(fields, "objects", e.objects, "refused", e.refused)
	}
	if len(e.refusedIDs) > 0 {
		fields = append(fields, "refused_ids", e.refusedIDs)
	}
	logger.WithPrefix("access").Info("repository access", fields...)
}

// clean makes a value from the client safe for one log line.
func clean(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == maxValue {
			b.WriteString("…")
			break
		}
		if !unicode.IsPrint(r) {
			r = unicode.ReplacementChar
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
