package github

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// failingGitHub answers matching requests with status, the first fails times.
type failingGitHub struct {
	mu         sync.Mutex
	method     string
	pathPart   string
	status     int
	retryAfter string
	fails      int
	requests   []string
}

func (o *failingGitHub) override(next func(http.ResponseWriter, *http.Request) bool) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		o.mu.Lock()
		o.requests = append(o.requests, r.Method+" "+r.URL.Path)
		fail := o.fails > 0 && r.Method == o.method && strings.Contains(r.URL.Path, o.pathPart)
		if fail {
			o.fails--
		}
		o.mu.Unlock()
		if !fail {
			return next(w, r)
		}
		if o.retryAfter != "" {
			w.Header().Set("Retry-After", o.retryAfter)
		}
		w.WriteHeader(o.status)
		_, _ = w.Write([]byte(`{"message":"secret response body"}`))
		return true
	}
}

func (o *failingGitHub) count(request string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, r := range o.requests {
		if r == request {
			n++
		}
	}
	return n
}

func retryingForge(t *testing.T, o *failingGitHub) *Forge {
	t.Helper()
	f := newPRFake(t)
	f.g.override = o.override(f.g.override)
	fg := f.g.forge(t, adminToken)
	fg.client.retryReads = true
	return fg
}

func checkUnavailable(t *testing.T, err error, status int) {
	t.Helper()
	var unavailable *domain.ForgeUnavailableError
	if !errors.As(err, &unavailable) || unavailable.Status != status || unavailable.Forge != "GitHub" {
		t.Errorf("err = %v, want GitHub unavailable with %d", err, status)
	}
}

func TestForgeReadRetry(t *testing.T) {
	const get = "GET /repos/acme/app/pulls/7"
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
		fails      int
		requests   int
		ok         bool
	}{
		{"recovers", 503, "0", 1, 2, true},
		{"only once", 503, "0", 5, 2, false},
		{"502", 502, "0", 1, 2, true},
		{"504", 504, "0", 1, 2, true},
		{"500 is not retried", 500, "0", 1, 1, false},
		{"long Retry-After is not waited for", 503, "4", 1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &failingGitHub{method: "GET", pathPart: "/pulls/7", status: tc.status, retryAfter: tc.retryAfter, fails: tc.fails}
			_, err := retryingForge(t, o).GetPullRequest(t.Context(), appRef, 7)
			if tc.ok && err != nil {
				t.Errorf("err = %v", err)
			} else if !tc.ok {
				checkUnavailable(t, err, tc.status)
			}
			if n := o.count(get); n != tc.requests {
				t.Errorf("%d requests, want %d", n, tc.requests)
			}
		})
	}
}

func TestForgeReadRetryDeadline(t *testing.T) {
	o := &failingGitHub{method: "GET", pathPart: "/pulls/7", status: 503, retryAfter: "3", fails: 5}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	// No time for the wait: GitHub's answer is reported, not a timeout.
	_, err := retryingForge(t, o).GetPullRequest(ctx, appRef, 7)
	checkUnavailable(t, err, 503)
	if n := o.count("GET /repos/acme/app/pulls/7"); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestReadRetryDelay(t *testing.T) {
	for _, tc := range []struct {
		err  *StatusError
		want time.Duration
		ok   bool
	}{
		{&StatusError{Status: 503}, readRetryWait, true},
		{&StatusError{Status: 503, retryAfter: 3 * time.Second, hasRetryAfter: true}, 3 * time.Second, true},
		{&StatusError{Status: 404}, 0, false},
	} {
		if d, ok := readRetryDelay(tc.err); d != tc.want || ok != tc.ok {
			t.Errorf("readRetryDelay(%+v) = %v, %v", tc.err, d, ok)
		}
	}
}

func TestForgeUnavailableChecks(t *testing.T) {
	o := &failingGitHub{method: "GET", pathPart: "/check-runs", status: 503, retryAfter: "0", fails: 5}
	_, err := retryingForge(t, o).ListChecks(t.Context(), appRef, prHead)
	checkUnavailable(t, err, 503)
	if n := o.count("GET /repos/acme/app/commits/" + prHead + "/check-runs"); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestForgeWritesAreNotRetried(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		call         func(*Forge) error
	}{
		{"PUT", "/repos/acme/app/pulls/7/merge", func(f *Forge) error {
			_, err := f.MergePullRequest(t.Context(), appRef, 7, domain.ForgePRMergeRequest{HeadSHA: prHead})
			return err
		}},
		{"POST", "/repos/acme/app/pulls/7/reviews", func(f *Forge) error {
			_, err := f.ReviewPullRequest(t.Context(), appRef, 7, domain.ForgePRReviewRequest{Event: "APPROVE", HeadSHA: prHead})
			return err
		}},
		{"PATCH", "/repos/acme/app/pulls/7", func(f *Forge) error {
			_, err := f.ClosePullRequest(t.Context(), appRef, 7, domain.ForgePRCloseRequest{})
			return err
		}},
		{"DELETE", "/repos/acme/app/git/refs/heads/dependabot/go/x", func(f *Forge) error {
			return f.DeleteBranch(t.Context(), appRef, "dependabot/go/x")
		}},
		{"POST", "/repos/acme/app/actions/runs/900/rerun-failed-jobs", func(f *Forge) error {
			return f.RerunFailedJobs(t.Context(), appRef, 900)
		}},
		{"POST", "/repos/acme/app/actions/runs/900/cancel", func(f *Forge) error {
			return f.CancelRun(t.Context(), appRef, 900, false)
		}},
		{"POST", "/repos/acme/app/actions/runs/900/force-cancel", func(f *Forge) error {
			return f.CancelRun(t.Context(), appRef, 900, true)
		}},
		{"POST", "/repos/acme/app/actions/workflows/check.yml/dispatches", func(f *Forge) error {
			_, err := f.DispatchWorkflow(t.Context(), appRef, domain.ForgeDispatch{Workflow: "check.yml", Ref: "main"})
			return err
		}},
	} {
		o := &failingGitHub{method: tc.method, pathPart: tc.path, status: 503, retryAfter: "0", fails: 5}
		checkUnavailable(t, tc.call(retryingForge(t, o)), 503)
		if !slices.Equal(o.requests, []string{tc.method + " " + tc.path}) {
			t.Errorf("requests = %v, want one %s %s", o.requests, tc.method, tc.path)
		}
	}
}
