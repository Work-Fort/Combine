package hive

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/health"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

func TestBundleSync(t *testing.T) {
	const good = `{"version": "v1", "max_age": "20s", "bundles": [{"name": "ops", "grants": [
		{"permission": "combine:policy:read"}, {"permission": "combine:repo:read"},
		{"permission": "combine:bundle:read", "scope": {"bundle": "p/*"}}]}],
		"assignments": [{"id": "a", "bundle": "ops", "principals": ["bot"]}]}`
	status, body, path := http.StatusOK, good, ""
	teams, st, _ := newHive(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	var logs bytes.Buffer
	s := NewBundleSyncer(teams.client, st, log.New(&logs))
	ctx := context.Background()
	now := time.Now()
	s.now = func() time.Time { return now }
	sync := func() error {
		err := s.Sync(ctx)
		s.report(ctx, err)
		return err
	}
	may := func(capability string) bool {
		t.Helper()
		// As Git hooks do it, from the database alone.
		snap, err := policy.Resolve(ctx, st, nil, policy.Bootstrap{Admins: []string{"root"}, HiveTeams: true})
		if err != nil {
			t.Fatal(err)
		}
		return snap.Policy.Allows(policy.Caller{Subject: "bot"}, capability, "repo", "")
	}
	expect := func(ordinary, privileged bool, severity, message string) {
		t.Helper()
		if may("repo:read") != ordinary || may(policy.CapPolicyRead) != privileged {
			t.Errorf("repo:read %t, policy:read %t; want %t, %t", may("repo:read"), may(policy.CapPolicyRead), ordinary, privileged)
		}
		if h := s.HealthCheck(ctx); h.Severity != severity || !strings.Contains(h.Message, message) {
			t.Errorf("health = %+v, want %s %q", h, severity, message)
		}
	}

	// Nothing applies before the first fetch.
	status = http.StatusForbidden
	if err := sync(); err == nil {
		t.Fatal("accepted a 403")
	}
	expect(false, false, health.SeverityOK, "waiting")
	s.started = now.Add(-time.Hour)
	expect(false, false, health.SeverityWarning, "no bundles have ever been fetched")

	status = http.StatusOK
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	if path != "/v1/policy/shared/bundles" {
		t.Errorf("path = %q", path)
	}
	expect(true, true, health.SeverityOK, "old")
	if got := testutil.ToFloat64(bundlesSuccessGauge); got != float64(now.Unix()) {
		t.Errorf("gauge = %v", got)
	}
	if n := strings.Count(logs.String(), "combine:bundle:read"); n != 1 {
		t.Errorf("the refused grant was logged %d times:\n%s", n, &logs)
	}
	if got := s.interval(ctx); got != 10*time.Second {
		t.Errorf("interval = %s, want half the max age", got)
	}

	// Bad answers keep the copy, which gets old.
	if err := st.ReplacePolicyBundles(ctx, good, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{"not JSON": "<html>", "empty": "{}", "no max age": `{"version": "v2"}`} {
		body = bad
		if err := sync(); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if got, err := st.GetPolicyBundles(ctx); err != nil || got.Data != good || got.LastError == "" {
			t.Errorf("%s: copy = %+v, %v", name, got, err)
		}
	}
	expect(true, false, health.SeverityWarning, "past their max age")

	// The next fetch brings the privileged grants back, without a new log entry
	// for the same version.
	body = good
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	expect(true, true, health.SeverityOK, "old")
	if n := strings.Count(logs.String(), "combine:bundle:read"); n != 1 {
		t.Errorf("the refused grant was logged %d times", n)
	}

	body = `{"version": "v2", "max_age": "900s"}`
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	expect(false, false, health.SeverityOK, "old")
	if got := s.interval(ctx); got != domain.DefaultHiveSyncInterval {
		t.Errorf("interval = %s", got)
	}
}
