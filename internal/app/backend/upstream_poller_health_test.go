package backend

import (
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/health"
)

// healthSeries lists the repo labels of this file's test repositories
// ("health-*") on the last-success gauge; other tests add their own.
func healthSeries(t *testing.T) []string {
	t.Helper()
	ch := make(chan prometheus.Metric, 100)
	upstreamPollLastSuccess.Collect(ch)
	close(ch)
	var out []string
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatal(err)
		}
		for _, l := range pb.GetLabel() {
			if l.GetName() == "repo" && strings.HasPrefix(l.GetValue(), "health-") {
				out = append(out, l.GetValue())
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestPollHealth_Check(t *testing.T) {
	start := time.Unix(1_000_000, 0)
	h := newPollHealth()

	if r := h.check(start); r.Severity != health.SeverityOK || r.Message != "polling is off" {
		t.Errorf("before tracking = %+v", r)
	}
	h.track(start, time.Minute, nil)
	if r := h.check(start); r.Severity != health.SeverityOK || !strings.Contains(r.Message, "no repositories") {
		t.Errorf("no repos = %+v", r)
	}

	h.track(start, time.Minute, map[int64]string{1: "health-a", 2: "health-b"})
	if r := h.check(start.Add(14 * time.Minute)); r.Severity != health.SeverityOK {
		t.Errorf("within grace = %+v, want ok", r)
	}
	h.success(1, start.Add(10*time.Minute))
	r := h.check(start.Add(15 * time.Minute))
	if r.Severity != health.SeverityWarning || r.Message != "1 of 2 repositories have not polled successfully in 15m0s" {
		t.Errorf("one stale = %+v", r)
	}
	if strings.Contains(r.Message, "health-") {
		t.Errorf("message names a repository: %q", r.Message)
	}
	if got := testutil.ToFloat64(upstreamPollLastSuccess.WithLabelValues("health-a")); got != float64(start.Add(10*time.Minute).Unix()) {
		t.Errorf("last success gauge = %v", got)
	}

	// A longer interval stretches the threshold to 3 intervals.
	h.track(start, 10*time.Minute, map[int64]string{1: "health-a", 2: "health-b"})
	if r := h.check(start.Add(29 * time.Minute)); r.Severity != health.SeverityOK {
		t.Errorf("29m at 10m interval = %+v, want ok", r)
	}

	// Renames move the series; dropped repositories lose theirs.
	h.track(start, time.Minute, map[int64]string{1: "health-a2"})
	if got := healthSeries(t); strings.Join(got, ",") != "health-a2" {
		t.Errorf("series = %v, want [health-a2]", got)
	}
	if got := testutil.ToFloat64(upstreamPollLastSuccess.WithLabelValues("health-a2")); got != float64(start.Add(10*time.Minute).Unix()) {
		t.Errorf("renamed gauge = %v", got)
	}
	h.track(start, 0, nil)
	if got := healthSeries(t); len(got) != 0 {
		t.Errorf("series after polling off = %v, want none", got)
	}
	if r := h.check(start); r.Message != "polling is off" {
		t.Errorf("off = %+v", r)
	}
}

func TestUpstreamPoller_HealthFollowsPolls(t *testing.T) {
	eachStore(t, func(t *testing.T, st domain.Store) {
		e := newPollEnv(t, st)
		repo := e.repo()
		start := e.g.clock()
		e.poller.health.track(start, time.Minute, map[int64]string{repo.ID: repo.Name})
		defer e.poller.health.track(start, 0, nil)

		// A failing source keeps the repository from counting as polled.
		e.g.fail["/actions/runs"] = http.StatusForbidden
		errsBefore := testutil.ToFloat64(upstreamPollErrorsTotal.WithLabelValues("forbidden"))
		e.g.now = start.Add(16 * time.Minute)
		e.poller.pollOnce(t.Context(), repo, 30)
		if got := testutil.ToFloat64(upstreamPollErrorsTotal.WithLabelValues("forbidden")); got != errsBefore+1 {
			t.Errorf("forbidden errors = %v, want %v", got, errsBefore+1)
		}
		if r := e.poller.HealthCheck(t.Context()); r.Severity != health.SeverityWarning {
			t.Errorf("after failing poll = %+v, want warning", r)
		}

		// Denied sources are skipped for a while, which is still no success.
		delete(e.g.fail, "/actions/runs")
		e.g.now = start.Add(17 * time.Minute)
		e.poller.pollOnce(t.Context(), repo, 30)
		if r := e.poller.HealthCheck(t.Context()); r.Severity != health.SeverityWarning {
			t.Errorf("after skipped source = %+v, want warning", r)
		}

		e.g.now = start.Add(40 * time.Minute)
		e.poller.pollOnce(t.Context(), repo, 30)
		if r := e.poller.HealthCheck(t.Context()); r.Severity != health.SeverityOK {
			t.Errorf("after a clean poll = %+v, want ok", r)
		}
		if got := testutil.ToFloat64(upstreamPollLastSuccess.WithLabelValues(repo.Name)); got != float64(e.g.clock().Unix()) {
			t.Errorf("last success gauge = %v, want %v", got, e.g.clock().Unix())
		}
	})
}
