package health

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func fixed(sev, msg string) CheckFunc {
	return func(context.Context) domain.HealthResult { return domain.HealthResult{Severity: sev, Message: msg} }
}

func TestReport_Status(t *testing.T) {
	for _, tc := range []struct {
		name string
		sevs []string
		want string
		code int
	}{
		{"none", nil, StatusHealthy, http.StatusOK},
		{"ok", []string{domain.HealthOK, domain.HealthOK}, StatusHealthy, http.StatusOK},
		{"warning", []string{domain.HealthOK, domain.HealthWarning}, StatusDegraded, StatusCodeDegraded},
		{"error wins", []string{domain.HealthWarning, domain.HealthError, domain.HealthOK}, StatusUnhealthy, http.StatusServiceUnavailable},
		{"unknown is error", []string{"bogus"}, StatusUnhealthy, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			for i, sev := range tc.sevs {
				reg.Register(string(rune('a'+i)), fixed(sev, ""))
			}
			rep := reg.Report(t.Context())
			if rep.Status != tc.want || StatusCode(rep) != tc.code {
				t.Errorf("status = %q (%d), want %q (%d)", rep.Status, StatusCode(rep), tc.want, tc.code)
			}
			if len(rep.Checks) != len(tc.sevs) {
				t.Errorf("checks = %d, want %d", len(rep.Checks), len(tc.sevs))
			}
		})
	}
}

func TestReport_NilRegistryExtraSorted(t *testing.T) {
	var reg *Registry
	rep := reg.Report(t.Context(), Check{"zeta", fixed(domain.HealthOK, "")}, Check{"alpha", fixed(domain.HealthOK, "")})
	if len(rep.Checks) != 2 || rep.Checks[0].Name != "alpha" || rep.Checks[1].Name != "zeta" {
		t.Errorf("checks = %+v, want alpha, zeta", rep.Checks)
	}
}

func TestContext(t *testing.T) {
	if FromContext(t.Context()) != nil {
		t.Fatal("empty context has a registry")
	}
	reg := NewRegistry()
	if FromContext(WithContext(t.Context(), reg)) != reg {
		t.Fatal("registry not returned")
	}
}

func TestHeartbeat(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	clock := func() time.Time { return now }
	h := NewHeartbeat(clock)

	if r := h.Check(time.Minute); r.Severity != domain.HealthOK {
		t.Errorf("fresh heartbeat = %+v, want ok", r)
	}
	now = now.Add(2 * time.Minute)
	h.Failure("the last sync failed")
	r := h.Check(time.Minute)
	if r.Severity != domain.HealthWarning || !strings.Contains(r.Message, "none since start") || !strings.Contains(r.Message, "the last sync failed") {
		t.Errorf("never succeeded = %+v, want warning", r)
	}

	h.Success()
	if r := h.Check(time.Minute); r.Severity != domain.HealthOK {
		t.Errorf("after success = %+v, want ok", r)
	}
	if !h.LastSuccess().Equal(now) {
		t.Errorf("LastSuccess = %v, want %v", h.LastSuccess(), now)
	}
	now = now.Add(time.Minute)
	if r := h.Check(time.Minute); r.Severity != domain.HealthWarning || strings.Contains(r.Message, "since start") {
		t.Errorf("stale = %+v, want warning without 'since start'", r)
	}
}
