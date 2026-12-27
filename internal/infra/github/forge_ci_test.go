package github

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
)

const ciSHA = "0123456789abcdef0123456789abcdef01234567"

// ciFake serves the CI endpoints of acme/app and redirects job logs to a
// second host, like GitHub does.
type ciFake struct {
	g          *fakeGitHub
	logs       *httptest.Server
	logAuth    atomic.Value // Authorization header seen by the log host
	reruns     atomic.Int64
	checksDeny atomic.Bool
	rerunMsg   atomic.Value
}

func newCIFake(t *testing.T) *ciFake {
	t.Helper()
	f := &ciFake{g: newFakeGitHub(t)}
	f.rerunMsg.Store("")
	f.logs = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.logAuth.Store(r.Header.Get("Authorization"))
		if r.URL.Query().Get("sig") != "s3cret" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", 100) + "\nlast line\n"))
	}))
	t.Cleanup(f.logs.Close)
	f.g.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer ghp_wrong" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return true
		}
		if r.Header.Get("Authorization") == "Bearer ghp_actions_only" && strings.HasSuffix(r.URL.Path, "/check-runs") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
			return true
		}
		if r.Header.Get("Authorization") == "Bearer ghp_none" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
			return true
		}
		write := func(body string) bool {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return true
		}
		switch {
		case r.URL.Path == "/repos/acme/app/pulls/7":
			return write(`{"number":7,"head":{"sha":"` + ciSHA + `"}}`)
		case r.URL.Path == "/repos/acme/app/commits/"+ciSHA+"/check-runs":
			if r.URL.Query().Get("filter") != "latest" {
				t.Errorf("check-runs query = %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=2>; rel="next"`, f.g.URL))
				return write(`{"total_count":3,"check_runs":[
					{"id":501,"name":"test","status":"completed","conclusion":"failure","html_url":"https://github.com/acme/app/actions/runs/900/job/501","app":{"slug":"github-actions"},"started_at":"2026-12-16T10:00:00Z","completed_at":"2026-12-16T10:05:00Z"},
					{"id":502,"name":"lint","status":"in_progress","conclusion":null,"html_url":"https://github.com/acme/app/actions/runs/900/job/502","app":{"slug":"github-actions"}}]}`)
			}
			return write(`{"total_count":3,"check_runs":[{"id":77,"name":"codecov","status":"completed","conclusion":"success","html_url":"https://codecov.example/x","app":{"slug":"codecov"}}]}`)
		case r.URL.Path == "/repos/acme/app/commits/badsha/check-runs":
			w.WriteHeader(http.StatusUnprocessableEntity)
			return write(`{"message":"No commit found for SHA: badsha"}`)
		case r.URL.Path == "/repos/acme/app/actions/runs" && r.URL.Query().Get("head_sha") == ciSHA:
			return write(`{"workflow_runs":[{"id":900,"head_sha":"` + ciSHA + `","status":"completed","conclusion":"failure"}]}`)
		case r.URL.Path == "/repos/acme/app/commits/"+ciSHA+"/status":
			return write(`{"state":"pending","statuses":[]}`)
		case r.URL.Path == "/repos/acme/app/actions/runs/900/jobs":
			return write(`{"jobs":[{"id":501,"run_id":900,"name":"test","status":"completed","conclusion":"failure"}]}`)
		case r.URL.Path == "/repos/acme/app/actions/runs/900":
			return write(`{"id":900,"name":"CI","head_sha":"` + ciSHA + `","status":"completed","conclusion":"failure","run_attempt":1}`)
		case r.URL.Path == "/repos/acme/app/actions/jobs/501":
			return write(`{"id":501,"run_id":900,"name":"test","status":"completed","conclusion":"failure","head_sha":"` + ciSHA + `",
				"steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-12-16T10:00:00Z","completed_at":"2026-12-16T10:00:01Z"},
				{"number":2,"name":"Test","status":"completed","conclusion":"failure","started_at":"2026-12-16T10:00:01Z","completed_at":"2026-12-16T10:05:00Z"}]}`)
		case r.URL.Path == "/repos/acme/app/actions/jobs/501/logs":
			w.Header().Set("Location", f.logs.URL+"/log?sig=s3cret")
			w.WriteHeader(http.StatusFound)
			return true
		case r.URL.Path == "/repos/acme/app/actions/jobs/502/logs":
			w.Header().Set("Location", "http://insecure.example/log")
			w.WriteHeader(http.StatusFound)
			return true
		case r.URL.Path == "/repos/acme/app/actions/runs/900/rerun-failed-jobs":
			if r.Method != http.MethodPost {
				t.Errorf("rerun method = %s", r.Method)
			}
			if msg := f.rerunMsg.Load().(string); msg != "" {
				w.WriteHeader(http.StatusForbidden)
				return write(`{"message":"` + msg + `"}`)
			}
			f.reruns.Add(1)
			w.WriteHeader(http.StatusCreated)
			return write(`{}`)
		}
		return false
	}
	return f
}

// forge returns an adapter whose transport trusts both fake hosts.
func (f *ciFake) forge(t *testing.T, token string) *Forge {
	t.Helper()
	pool := f.g.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	pool.AddCert(f.logs.Certificate())
	return f.g.forge(t, token)
}

func TestForgeCI(t *testing.T) {
	f := newCIFake(t)
	fg := f.forge(t, adminToken)
	ctx := t.Context()

	sha, err := fg.PullRequestHead(ctx, appRef, 7)
	if err != nil || sha != ciSHA {
		t.Fatalf("PullRequestHead = %q, %v", sha, err)
	}
	if _, err := fg.PullRequestHead(ctx, appRef, 8); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown PR = %v, want ErrForgeNotFound", err)
	}

	checks, err := fg.ListChecks(ctx, appRef, ciSHA)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]domain.ForgeCheck{}
	for _, c := range checks {
		got[c.Name] = c
	}
	if len(checks) != 3 || checks[0].Name != "codecov" {
		t.Fatalf("checks = %+v", checks)
	}
	if c := got["test"]; c.State != "failure" || c.RunID != 900 || c.JobID != 501 || !c.Failed() || c.StartedAt == nil {
		t.Errorf("test check = %+v", c)
	}
	if c := got["lint"]; c.State != domain.ForgeCheckPending || c.JobID != 502 {
		t.Errorf("lint check = %+v", c)
	}
	if c := got["codecov"]; c.State != "success" || c.JobID != 0 || c.RunID != 0 {
		t.Errorf("codecov check = %+v", c)
	}
	if _, err := fg.ListChecks(ctx, appRef, "badsha"); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown sha = %v", err)
	}

	job, err := fg.GetJob(ctx, appRef, 501)
	if err != nil || job.RunID != 900 || len(job.Steps) != 2 || !job.Steps[1].Failed() || job.Steps[1].StartedAt == nil {
		t.Fatalf("GetJob = %+v, %v", job, err)
	}

	// The log host gets no token; long logs keep their tail.
	log, truncated, err := fg.JobLog(ctx, appRef, 501, 20)
	if err != nil {
		t.Fatal(err)
	}
	if !truncated || string(log) != "xxxxxxxxx\nlast line\n" {
		t.Errorf("JobLog = %q, %v", log, truncated)
	}
	if auth := f.logAuth.Load(); auth != "" {
		t.Errorf("log host got Authorization %q", auth)
	}
	if log, truncated, err := fg.JobLog(ctx, appRef, 501, 1<<20); err != nil || truncated || !bytes.HasSuffix(log, []byte("last line\n")) {
		t.Errorf("JobLog full = %d bytes, %v, %v", len(log), truncated, err)
	}
	if _, _, err := fg.JobLog(ctx, appRef, 502, 1<<20); err == nil || !strings.Contains(err.Error(), "invalid download URL") {
		t.Errorf("http redirect = %v", err)
	}
	if _, _, err := fg.JobLog(ctx, appRef, 503, 1<<20); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown job log = %v", err)
	}

	run, err := fg.GetRun(ctx, appRef, 900)
	if err != nil || !run.Completed() || run.HeadSHA != ciSHA {
		t.Fatalf("GetRun = %+v, %v", run, err)
	}
	if err := fg.RerunFailedJobs(ctx, appRef, 900); err != nil || f.reruns.Load() != 1 {
		t.Fatalf("RerunFailedJobs = %v (%d)", err, f.reruns.Load())
	}
	f.rerunMsg.Store("This workflow is already running")
	if err := fg.RerunFailedJobs(ctx, appRef, 900); !errors.Is(err, domain.ErrForgeCIRunInProgress) {
		t.Errorf("rerun while running = %v", err)
	}
	f.rerunMsg.Store("Resource not accessible by personal access token")
	var perm *domain.ForgePermissionError
	if err := fg.RerunFailedJobs(ctx, appRef, 900); !errors.As(err, &perm) || perm.Permission != "actions:write" || !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("rerun without actions:write = %v", err)
	}
}

func TestForgeCIPermissions(t *testing.T) {
	f := newCIFake(t)
	ctx := t.Context()

	// A token that may not read checks falls back to the Actions jobs.
	checks, err := f.forge(t, "ghp_actions_only").ListChecks(ctx, appRef, ciSHA)
	if err != nil || len(checks) != 1 || checks[0].JobID != 501 || checks[0].RunID != 900 || checks[0].State != "failure" {
		t.Fatalf("Actions fallback = %+v, %v", checks, err)
	}

	none := f.forge(t, "ghp_none")
	var perm *domain.ForgePermissionError
	if _, err := none.GetJob(ctx, appRef, 501); !errors.As(err, &perm) || perm.Permission != "actions:read" {
		t.Errorf("GetJob without actions:read = %v", err)
	}
	if _, _, err := none.JobLog(ctx, appRef, 501, 100); !errors.As(err, &perm) || perm.Permission != "actions:read" {
		t.Errorf("JobLog without actions:read = %v", err)
	}
	if _, err := none.ListChecks(ctx, appRef, ciSHA); !errors.As(err, &perm) || !strings.Contains(perm.Permission, "checks:read") {
		t.Errorf("ListChecks without permissions = %v", err)
	}
	if _, err := f.forge(t, "ghp_wrong").GetRun(ctx, appRef, 900); !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("bad token = %v", err)
	}
}

// TestForgeCIJoblessRunsAndStatuses covers what GitHub makes no check run for:
// workflow runs without jobs, and commit statuses.
func TestForgeCIJoblessRunsAndStatuses(t *testing.T) {
	const (
		base    = "/repos/acme/app"
		runs    = base + "/actions/runs"
		status  = base + "/commits/" + ciSHA + "/status"
		denied  = `{"message":"Resource not accessible by personal access token"}`
		jobless = "broken=failure deploy=pending nightly=startup_failure "
	)
	for _, tc := range []struct {
		name, token string
		fail        map[string]int // status by path
		want        string         // name=state, sorted by name
		err         error
	}{
		{
			"check runs", adminToken, nil,
			"broken=failure codecov=success deploy=pending ext/error=failure ext/failure=failure ext/pending=pending ext/success=success lint=pending nightly=startup_failure test=failure", nil,
		},
		{
			"Actions fallback", "ghp_actions_only", nil,
			"broken=failure deploy=pending ext/error=failure ext/failure=failure ext/pending=pending ext/success=success nightly=startup_failure test=failure", nil,
		},
		{
			"check runs, statuses denied", adminToken,
			map[string]int{status: 403},
			"broken=failure codecov=success deploy=pending lint=pending nightly=startup_failure test=failure", nil,
		},
		{
			"Actions fallback, statuses denied", "ghp_actions_only",
			map[string]int{status: 403},
			jobless + "test=failure", nil,
		},
		{
			"check runs, Actions denied", adminToken,
			map[string]int{runs: 403},
			"codecov=success ext/error=failure ext/failure=failure ext/pending=pending ext/success=success lint=pending test=failure", nil,
		},
		{"checks and Actions denied", "ghp_actions_only", map[string]int{runs: 403}, "", domain.ErrForgeAccessDenied},
		// Only a missing permission may hide checks, not an outage.
		{"runs unavailable", adminToken, map[string]int{runs: 500}, "", &domain.ForgeUnavailableError{}},
		{"statuses unavailable", adminToken, map[string]int{status: 500}, "", &domain.ForgeUnavailableError{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCIFake(t)
			next := f.g.override
			f.g.override = func(w http.ResponseWriter, r *http.Request) bool {
				if code := tc.fail[r.URL.Path]; code != 0 {
					w.WriteHeader(code)
					_, _ = w.Write([]byte(denied))
					return true
				}
				body := ""
				switch r.URL.Path {
				case runs:
					body = `{"workflow_runs":[
						{"id":900,"name":"CI","status":"completed","conclusion":"failure"},
						{"id":901,"name":"nightly","status":"completed","conclusion":"startup_failure","html_url":"https://github.com/acme/app/actions/runs/901"},
						{"id":902,"name":"broken","status":"completed","conclusion":"failure"},
						{"id":903,"name":"deploy","status":"queued","conclusion":null}]}`
				case runs + "/901/jobs", runs + "/902/jobs", runs + "/903/jobs":
					body = `{"total_count":0,"jobs":[]}`
				case status:
					if r.URL.Query().Get("page") == "1" {
						w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=2>; rel="next"`, f.g.URL))
						body = `{"state":"failure","statuses":[
							{"id":31,"context":"ext/success","state":"success","target_url":"https://ci.example/31"},
							{"id":32,"context":"ext/pending","state":"pending","target_url":null}]}`
					} else {
						body = `{"state":"failure","statuses":[
							{"id":33,"context":"ext/failure","state":"failure"},
							{"id":34,"context":"ext/error","state":"error"}]}`
					}
				default:
					return next(w, r)
				}
				_, _ = w.Write([]byte(body))
				return true
			}

			checks, err := f.forge(t, tc.token).ListChecks(t.Context(), appRef, ciSHA)
			if tc.err != nil {
				var unavailable *domain.ForgeUnavailableError
				if _, outage := tc.err.(*domain.ForgeUnavailableError); outage && !errors.As(err, &unavailable) || !outage && !errors.Is(err, tc.err) {
					t.Fatalf("err = %v, want %v", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, c := range checks {
				got = append(got, c.Name+"="+c.State)
				if want := c.State == "failure" || c.State == "startup_failure"; c.Failed() != want {
					t.Errorf("%s: Failed() = %v", c.Name, c.Failed())
				}
				switch c.Name {
				case "nightly":
					want := domain.ForgeCheck{
						Name: "nightly", State: "startup_failure", Status: "completed", Conclusion: "startup_failure",
						RunID: 901, HTMLURL: "https://github.com/acme/app/actions/runs/901", App: "github-actions",
					}
					if c != want {
						t.Errorf("jobless run = %+v", c)
					}
				case "deploy":
					if c.Status != "queued" || c.Conclusion != "" || c.RunID != 903 {
						t.Errorf("queued run = %+v", c)
					}
				case "ext/success":
					if want := (domain.ForgeCheck{Name: "ext/success", State: "success", Status: "completed", Conclusion: "success", CheckID: 31, HTMLURL: "https://ci.example/31"}); c != want {
						t.Errorf("success status = %+v", c)
					}
				case "ext/pending":
					if c.Status != "in_progress" || c.Conclusion != "" || c.HTMLURL != "" {
						t.Errorf("pending status = %+v", c)
					}
				case "ext/error":
					if c.Status != "completed" || c.Conclusion != "failure" {
						t.Errorf("error status = %+v", c)
					}
				}
			}
			if s := strings.Join(got, " "); s != tc.want {
				t.Errorf("checks = %s\nwant     %s", s, tc.want)
			}
		})
	}
}
