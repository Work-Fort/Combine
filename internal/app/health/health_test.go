package health

import (
	"context"
	"testing"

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
	}{
		{"none", nil, StatusHealthy},
		{"ok", []string{domain.HealthOK, domain.HealthOK}, StatusHealthy},
		{"warning", []string{domain.HealthOK, domain.HealthWarning}, StatusDegraded},
		{"error wins", []string{domain.HealthWarning, domain.HealthError, domain.HealthOK}, StatusUnhealthy},
		{"unknown is error", []string{"bogus"}, StatusUnhealthy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			for i, sev := range tc.sevs {
				reg.Register(string(rune('a'+i)), fixed(sev, ""))
			}
			rep := reg.Report(t.Context())
			if rep.Status != tc.want {
				t.Errorf("status = %q, want %q", rep.Status, tc.want)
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
