package domain

import (
	"sync"
	"time"
)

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
func (h *Heartbeat) Check(staleAfter time.Duration) HealthResult {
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
			return HealthResult{Severity: HealthOK, Message: "waiting for the first successful run"}
		}
		return HealthResult{Severity: HealthOK, Message: "last success " + roundAge(now.Sub(h.success)) + " ago"}
	}
	msg := "no successful run in " + roundAge(age)
	if h.success.IsZero() {
		msg += " (none since start)"
	}
	if h.lastErr != "" {
		msg += ": " + h.lastErr
	}
	return HealthResult{Severity: HealthWarning, Message: msg}
}

func roundAge(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return d.Round(time.Minute).String()
}
