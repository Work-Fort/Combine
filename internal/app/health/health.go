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
	"sort"
	"sync"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Overall statuses.
const (
	StatusHealthy   = "healthy"
	StatusDegraded  = "degraded"
	StatusUnhealthy = "unhealthy"
)

// CheckFunc runs one check. The registry fills in the name.
type CheckFunc func(ctx context.Context) domain.HealthResult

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
		case domain.HealthOK:
		case domain.HealthWarning:
			if rep.Status == StatusHealthy {
				rep.Status = StatusDegraded
			}
		default:
			res.Severity = domain.HealthError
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
