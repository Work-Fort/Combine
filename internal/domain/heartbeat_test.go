package domain

import (
	"strings"
	"testing"
	"time"
)

func TestHeartbeat(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	clock := func() time.Time { return now }
	h := NewHeartbeat(clock)

	if r := h.Check(time.Minute); r.Severity != HealthOK {
		t.Errorf("fresh heartbeat = %+v, want ok", r)
	}
	now = now.Add(2 * time.Minute)
	h.Failure("the last sync failed")
	r := h.Check(time.Minute)
	if r.Severity != HealthWarning || !strings.Contains(r.Message, "none since start") || !strings.Contains(r.Message, "the last sync failed") {
		t.Errorf("never succeeded = %+v, want warning", r)
	}

	h.Success()
	if r := h.Check(time.Minute); r.Severity != HealthOK {
		t.Errorf("after success = %+v, want ok", r)
	}
	if !h.LastSuccess().Equal(now) {
		t.Errorf("LastSuccess = %v, want %v", h.LastSuccess(), now)
	}
	now = now.Add(time.Minute)
	if r := h.Check(time.Minute); r.Severity != HealthWarning || strings.Contains(r.Message, "since start") {
		t.Errorf("stale = %+v, want warning without 'since start'", r)
	}
}
