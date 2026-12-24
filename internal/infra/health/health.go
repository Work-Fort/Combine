// Package health reports the state of Combine's parts on GET /v1/health.
//
// The response has the same shape as the other WorkFort services: an overall
// status ("healthy", "degraded" or "unhealthy") and one result per check. A
// check with severity "error" makes the service unhealthy (503); one with
// severity "warning" makes it degraded (218), which still counts as up, so an
// outage of GitHub or Hive does not make Combine look down.
package health

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

// Overall statuses.
const (
	StatusHealthy   = "healthy"
	StatusDegraded  = "degraded"
	StatusUnhealthy = "unhealthy"
)

// Check severities.
const (
	SeverityOK      = "ok"
	SeverityWarning = "warning"
	SeverityError   = "error"
)

// StatusCodeDegraded is the HTTP status of a degraded report, as used across
// WorkFort.
const StatusCodeDegraded = 218

// Result is the outcome of one check. Report turns it into a CombineHealthCheck.
type Result struct {
	Name     string
	Severity string
	Message  string
}

// StatusCode is the HTTP status that goes with the report.
func StatusCode(r *combinev1.CombineHealth) int {
	switch r.GetStatus() {
	case StatusHealthy:
		return http.StatusOK
	case StatusDegraded:
		return StatusCodeDegraded
	default:
		return http.StatusServiceUnavailable
	}
}

// CheckFunc runs one check. The registry fills in the name.
type CheckFunc func(ctx context.Context) Result

// Registry holds named checks, run on every report.
type Registry struct {
	mu     sync.RWMutex
	checks map[string]CheckFunc
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{checks: make(map[string]CheckFunc)}
}

// Register adds or replaces the check called name.
func (r *Registry) Register(name string, fn CheckFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks[name] = fn
}

// Check is a named check passed to Report.
type Check struct {
	Name string
	Fn   CheckFunc
}

// Report runs every registered check plus extra and combines the results,
// sorted by name. A nil registry runs only extra.
func (r *Registry) Report(ctx context.Context, extra ...Check) *combinev1.CombineHealth {
	fns := make(map[string]CheckFunc)
	if r != nil {
		r.mu.RLock()
		for name, fn := range r.checks {
			fns[name] = fn
		}
		r.mu.RUnlock()
	}
	for _, c := range extra {
		fns[c.Name] = c.Fn
	}
	names := make([]string, 0, len(fns))
	for name := range fns {
		names = append(names, name)
	}
	sort.Strings(names)

	rep := &combinev1.CombineHealth{Status: StatusHealthy}
	for _, name := range names {
		res := fns[name](ctx)
		switch res.Severity {
		case SeverityOK:
		case SeverityWarning:
			if rep.Status == StatusHealthy {
				rep.Status = StatusDegraded
			}
		default:
			res.Severity = SeverityError
			rep.Status = StatusUnhealthy
		}
		rep.Checks = append(rep.Checks, &combinev1.CombineHealthCheck{Name: name, Severity: res.Severity, Message: res.Message})
	}
	return rep
}

type contextKey struct{}

// WithContext returns ctx carrying reg.
func WithContext(ctx context.Context, reg *Registry) context.Context {
	return context.WithValue(ctx, contextKey{}, reg)
}

// FromContext returns the registry in ctx, or nil.
func FromContext(ctx context.Context) *Registry {
	reg, _ := ctx.Value(contextKey{}).(*Registry)
	return reg
}

// Heartbeat tracks when a background task last succeeded. It is safe for
// concurrent use.
type Heartbeat struct {
	mu      sync.Mutex
	now     func() time.Time
	since   time.Time // start of the current wait for a success
	success time.Time
	lastErr string
}

// NewHeartbeat returns a heartbeat that counts staleness from now until the
// first success.
func NewHeartbeat(now func() time.Time) *Heartbeat {
	if now == nil {
		now = time.Now
	}
	return &Heartbeat{now: now, since: now()}
}

// Success records a successful run.
func (h *Heartbeat) Success() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.success, h.lastErr = h.now(), ""
}

// Failure records a failed run. reason must be safe to show without
// authentication.
func (h *Heartbeat) Failure(reason string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastErr = reason
}

// LastSuccess is the time of the last success, zero if none yet.
func (h *Heartbeat) LastSuccess() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.success
}

// Check reports a warning once no run has succeeded for staleAfter, counted
// from the last success or, before the first, from when the heartbeat began.
func (h *Heartbeat) Check(staleAfter time.Duration) Result {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	ref := h.success
	if ref.IsZero() {
		ref = h.since
	}
	age := now.Sub(ref)
	if age < staleAfter {
		if h.success.IsZero() {
			return Result{Severity: SeverityOK, Message: "waiting for the first successful run"}
		}
		return Result{Severity: SeverityOK, Message: "last success " + roundAge(now.Sub(h.success)) + " ago"}
	}
	msg := "no successful run in " + roundAge(age)
	if h.success.IsZero() {
		msg += " (none since start)"
	}
	if h.lastErr != "" {
		msg += ": " + h.lastErr
	}
	return Result{Severity: SeverityWarning, Message: msg}
}

func roundAge(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}
