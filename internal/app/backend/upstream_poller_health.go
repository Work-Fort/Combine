package backend

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/Work-Fort/Combine/internal/domain"
)

// pollStaleMin is the least time without a successful poll before a
// repository counts as stale; pollStaleIntervals scales it with the interval.
const (
	pollStaleMin       = 15 * time.Minute
	pollStaleIntervals = 3
	pollErrorPanic     = "panic"
)

var (
	upstreamPollLastSuccess = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "poll_last_success_timestamp_seconds",
		Help:      "Unix time of the last upstream event poll of a repository in which every source succeeded",
	}, []string{"repo"})
	upstreamPollErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "combine",
		Subsystem: "upstream",
		Name:      "poll_errors_total",
		Help:      "Total failed upstream event source polls by reason (rate_limited, forbidden, not_found, unauthorized, error, panic)",
	}, []string{"reason"})
)

// pollHealth tracks, per repository with upstream events, when its poll last
// fully succeeded in this process.
type pollHealth struct {
	mu       sync.Mutex
	interval time.Duration
	repos    map[int64]*repoPollHealth
}

type repoPollHealth struct {
	name    string
	since   time.Time // when the repository started being polled
	success time.Time
}

func newPollHealth() *pollHealth {
	return &pollHealth{repos: make(map[int64]*repoPollHealth)}
}

// track records the current interval and the repositories being polled, as
// id -> name. Repositories no longer polled are forgotten.
func (h *pollHealth) track(now time.Time, interval time.Duration, repos map[int64]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.interval = interval
	for id, r := range h.repos {
		name, ok := repos[id]
		if ok && name == r.name {
			continue
		}
		upstreamPollLastSuccess.DeleteLabelValues(r.name)
		if !ok {
			delete(h.repos, id)
			continue
		}
		r.name = name
		if !r.success.IsZero() {
			upstreamPollLastSuccess.WithLabelValues(name).Set(float64(r.success.Unix()))
		}
	}
	for id, name := range repos {
		if h.repos[id] == nil {
			h.repos[id] = &repoPollHealth{name: name, since: now}
		}
	}
}

// success records a poll of repository id in which every source succeeded.
func (h *pollHealth) success(id int64, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.repos[id]
	if r == nil {
		return
	}
	r.success = now
	upstreamPollLastSuccess.WithLabelValues(r.name).Set(float64(now.Unix()))
}

// check is a warning while any polled repository has had no successful poll
// for max(3 × interval, 15m). Repository names stay out of the message: the
// health endpoint needs no authentication and repositories may be private.
func (h *pollHealth) check(now time.Time) domain.HealthResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.interval == 0 {
		return domain.HealthResult{Severity: domain.HealthOK, Message: "polling is off"}
	}
	if len(h.repos) == 0 {
		return domain.HealthResult{Severity: domain.HealthOK, Message: "no repositories poll upstream events"}
	}
	staleAfter := max(pollStaleIntervals*h.interval, pollStaleMin)
	stale := 0
	for _, r := range h.repos {
		ref := r.success
		if ref.IsZero() {
			ref = r.since
		}
		if now.Sub(ref) >= staleAfter {
			stale++
		}
	}
	if stale > 0 {
		return domain.HealthResult{
			Severity: domain.HealthWarning,
			Message:  fmt.Sprintf("%d of %d repositories have not polled successfully in %s", stale, len(h.repos), staleAfter),
		}
	}
	return domain.HealthResult{Severity: domain.HealthOK, Message: fmt.Sprintf("%d repositories polled successfully within %s", len(h.repos), staleAfter)}
}

// HealthCheck reports whether upstream event polls keep succeeding. A stale
// poll is a warning, never an error: GitHub being down must not make Combine
// look down.
func (p *UpstreamPoller) HealthCheck(context.Context) domain.HealthResult {
	return p.health.check(p.now())
}
