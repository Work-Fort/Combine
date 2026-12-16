package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCICLI(t *testing.T) {
	t.Setenv("COMBINE_TOKEN", "cbk_testtoken")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/repos/org/app/ci/checks" && r.URL.Query().Get("pr") == "7":
			_, _ = w.Write([]byte(`{"repo":"org/app","upstream":"github.com/acme/app","sha":"0123456789abcdef","pr":7,
				"summary":{"total":2,"passed":1,"failed":1},
				"checks":[{"name":"lint","state":"success","run_id":900,"job_id":1},{"name":"codecov","state":"failure","html_url":"https://x"}]}`))
		case r.URL.Path == "/api/v1/repos/org/app/ci/checks" && r.URL.Query().Get("sha") == "abc1234":
			_, _ = w.Write([]byte(`{"sha":"abc1234","checks":[]}`))
		case r.URL.Path == "/api/v1/repos/org/app/ci/jobs/5/log":
			if r.Header.Get("Accept") == "application/json" {
				_, _ = w.Write([]byte(`{"job":{"id":5},"excerpt":["--- FAIL: TestX"],"truncated":false}`))
				return
			}
			_, _ = w.Write([]byte("full=" + r.URL.Query().Get("full") + "\n--- FAIL: TestX\n"))
		case r.URL.Path == "/api/v1/repos/org/app/ci/jobs/6/log":
			w.WriteHeader(http.StatusFailedDependency)
			_, _ = w.Write([]byte(`{"error":"the upstream token lacks the actions:read permission"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/ci/runs/900/rerun-failed":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"repo":"org/app","run_id":900,"head_sha":"0123456789abcdef","reruns":1,"max_reruns":2}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/ci/runs/901/rerun-failed":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"re-run limit reached for this commit","reruns":2,"max_reruns":2}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (string, error) {
		t.Helper()
		return runCLICmd(t, NewCICmd(), "", append(args, "--server-url", srv.URL)...)
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}

	out := must("checks", "org/app", "--pr", "7")
	for _, want := range []string{"lint", "success", "900", "codecov", "https://x", "github.com/acme/app @ 0123456789ab: 2 checks, 1 passed, 1 failed"} {
		if !strings.Contains(out, want) {
			t.Errorf("checks output lacks %q:\n%s", want, out)
		}
	}
	must("checks", "org/app", "--sha", "abc1234")
	if _, err := run("checks", "org/app"); err == nil {
		t.Error("checks without --pr or --sha succeeded")
	}
	if _, err := run("checks", "org/app", "--pr", "7", "--sha", "abc1234"); err == nil {
		t.Error("checks with --pr and --sha succeeded")
	}

	if out := must("logs", "org/app", "--job", "5"); out != "full=\n--- FAIL: TestX\n" {
		t.Errorf("logs = %q", out)
	}
	if out := must("logs", "org/app", "--job", "5", "--full"); !strings.HasPrefix(out, "full=true\n") {
		t.Errorf("logs --full = %q", out)
	}
	if out := must("logs", "org/app", "--job", "5", "--json"); !strings.Contains(out, `"excerpt"`) {
		t.Errorf("logs --json = %q", out)
	}
	if _, err := run("logs", "org/app", "--job", "6"); err == nil || !strings.Contains(err.Error(), "424") || !strings.Contains(err.Error(), "actions:read") {
		t.Errorf("logs error = %v", err)
	}
	if _, err := run("logs", "org/app"); err == nil {
		t.Error("logs without --job succeeded")
	}

	if out := must("rerun", "org/app", "--run", "900"); !strings.Contains(out, "re-run 1 of 2") {
		t.Errorf("rerun = %q", out)
	}
	if _, err := run("rerun", "org/app", "--run", "901"); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("rerun at limit = %v", err)
	}
}
