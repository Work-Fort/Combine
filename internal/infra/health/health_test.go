package health

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fixed(sev, msg string) CheckFunc {
	return func(context.Context) Result { return Result{Severity: sev, Message: msg} }
}

func TestReport_Status(t *testing.T) {
	for _, tc := range []struct {
		name string
		sevs []string
		want string
		code int
	}{
		{"none", nil, StatusHealthy, http.StatusOK},
		{"ok", []string{SeverityOK, SeverityOK}, StatusHealthy, http.StatusOK},
		{"warning", []string{SeverityOK, SeverityWarning}, StatusDegraded, StatusCodeDegraded},
		{"error wins", []string{SeverityWarning, SeverityError, SeverityOK}, StatusUnhealthy, http.StatusServiceUnavailable},
		{"unknown is error", []string{"bogus"}, StatusUnhealthy, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			for i, sev := range tc.sevs {
				reg.Register(string(rune('a'+i)), fixed(sev, ""))
			}
			rep := reg.Report(t.Context())
			if rep.Status != tc.want || rep.StatusCode() != tc.code {
				t.Errorf("status = %q (%d), want %q (%d)", rep.Status, rep.StatusCode(), tc.want, tc.code)
			}
			if len(rep.Checks) != len(tc.sevs) {
				t.Errorf("checks = %d, want %d", len(rep.Checks), len(tc.sevs))
			}
		})
	}
}

func TestReport_NilRegistryExtraSorted(t *testing.T) {
	var reg *Registry
	rep := reg.Report(t.Context(), Check{"zeta", fixed(SeverityOK, "")}, Check{"alpha", fixed(SeverityOK, "")})
	if len(rep.Checks) != 2 || rep.Checks[0].Name != "alpha" || rep.Checks[1].Name != "zeta" {
		t.Errorf("checks = %+v, want alpha, zeta", rep.Checks)
	}
}

func TestWriteReport(t *testing.T) {
	reg := NewRegistry()
	reg.Register("db", fixed(SeverityOK, ""))
	reg.Register("upstream-poller", fixed(SeverityWarning, "stale"))
	rec := httptest.NewRecorder()
	WriteReport(rec, reg.Report(t.Context()))
	if rec.Code != StatusCodeDegraded {
		t.Fatalf("code = %d, want 218", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	var body Report
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != StatusDegraded || len(body.Checks) != 2 || body.Checks[1].Message != "stale" {
		t.Errorf("body = %+v", body)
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

	if r := h.Check(time.Minute); r.Severity != SeverityOK {
		t.Errorf("fresh heartbeat = %+v, want ok", r)
	}
	now = now.Add(2 * time.Minute)
	h.Failure("the last sync failed")
	r := h.Check(time.Minute)
	if r.Severity != SeverityWarning || !strings.Contains(r.Message, "none since start") || !strings.Contains(r.Message, "the last sync failed") {
		t.Errorf("never succeeded = %+v, want warning", r)
	}

	h.Success()
	if r := h.Check(time.Minute); r.Severity != SeverityOK {
		t.Errorf("after success = %+v, want ok", r)
	}
	if !h.LastSuccess().Equal(now) {
		t.Errorf("LastSuccess = %v, want %v", h.LastSuccess(), now)
	}
	now = now.Add(time.Minute)
	if r := h.Check(time.Minute); r.Severity != SeverityWarning || strings.Contains(r.Message, "since start") {
		t.Errorf("stale = %+v, want warning without 'since start'", r)
	}
}
