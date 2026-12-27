// SPDX-License-Identifier: Apache-2.0
package e2e

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/combine-e2e/harness"
)

// TestForgeCI reads checks and a failed job's log from a fake GitHub and
// re-runs the failed jobs, through the CLI and the API.
func TestForgeCI(t *testing.T) {
	t.Parallel()
	const (
		token = "ghp_e2e_ci_token"
		sha   = "0123456789abcdef0123456789abcdef01234567"
	)
	var (
		mu      sync.Mutex
		reruns  int
		logAuth []string
	)
	jobLog := strings.Join([]string{
		"2026-12-16T10:00:00.0000000Z ##[group]Set up job",
		"2026-12-16T10:00:00.5000000Z setup error that is not in the failed step",
		"2026-12-16T10:00:02.0000000Z === RUN   TestBroken",
		"2026-12-16T10:00:02.1000000Z \x1b[31m--- FAIL: TestBroken (0.00s)\x1b[0m",
		"2026-12-16T10:00:02.1000000Z     broken_test.go:12: got 1, want 2",
		"2026-12-16T10:00:03.0000000Z ##[error]Process completed with exit code 1.",
		"2026-12-16T10:00:05.0000000Z Post job cleanup.",
	}, "\n") + "\n"

	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download/job-2.log" {
			mu.Lock()
			logAuth = append(logAuth, r.Header.Get("Authorization"))
			mu.Unlock()
			_, _ = w.Write([]byte(jobLog))
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/app/pulls/7":
			_, _ = w.Write([]byte(`{"number":7,"head":{"sha":"` + sha + `"}}`))
		case r.URL.Path == "/repos/acme/app/commits/"+sha+"/check-runs":
			_, _ = w.Write([]byte(`{"total_count":2,"check_runs":[
				{"id":1,"name":"lint","status":"completed","conclusion":"success","html_url":"https://github.com/acme/app/actions/runs/900/job/1","app":{"slug":"github-actions"}},
				{"id":2,"name":"test","status":"completed","conclusion":"failure","html_url":"https://github.com/acme/app/actions/runs/900/job/2","app":{"slug":"github-actions"}}]}`))
		case r.URL.Path == "/repos/acme/app/actions/runs" && r.URL.Query().Get("head_sha") == sha:
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":900,"head_sha":"` + sha + `","status":"completed","conclusion":"failure"}]}`))
		case r.URL.Path == "/repos/acme/app/commits/"+sha+"/status":
			_, _ = w.Write([]byte(`{"state":"pending","statuses":[]}`))
		case r.URL.Path == "/repos/acme/app/actions/jobs/2":
			_, _ = w.Write([]byte(`{"id":2,"run_id":900,"name":"test","status":"completed","conclusion":"failure","head_sha":"` + sha + `","steps":[
				{"number":1,"name":"Set up job","status":"completed","conclusion":"success","started_at":"2026-12-16T10:00:00Z","completed_at":"2026-12-16T10:00:01Z"},
				{"number":2,"name":"Test","status":"completed","conclusion":"failure","started_at":"2026-12-16T10:00:02Z","completed_at":"2026-12-16T10:00:03Z"},
				{"number":3,"name":"Post","status":"completed","conclusion":"success","started_at":"2026-12-16T10:00:04Z","completed_at":"2026-12-16T10:00:05Z"}]}`))
		case r.URL.Path == "/repos/acme/app/actions/jobs/2/logs":
			w.Header().Set("Location", srv.URL+"/download/job-2.log")
			w.WriteHeader(http.StatusFound)
		case r.URL.Path == "/repos/acme/app/actions/runs/900":
			_, _ = w.Write([]byte(`{"id":900,"head_sha":"` + sha + `","status":"completed","conclusion":"failure"}`))
		case r.URL.Path == "/repos/acme/app/actions/runs/901":
			_, _ = w.Write([]byte(`{"id":901,"head_sha":"` + sha + `","status":"in_progress"}`))
		case r.URL.Path == "/repos/acme/app/actions/runs/900/rerun-failed-jobs" && r.Method == http.MethodPost:
			mu.Lock()
			reruns++
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/repos/acme/app/actions/runs/901/cancel" && r.Method == http.MethodPost,
			r.URL.Path == "/repos/acme/app/actions/runs/901/force-cancel" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/repos/acme/app/actions/runs/900/cancel" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"Cannot cancel a workflow run that is completed."}`))
		case r.URL.Path == "/repos/acme/app/actions/workflows/check.yml/dispatches" && r.Method == http.MethodPost:
			var body struct {
				Ref    string            `json:"ref"`
				Inputs map[string]string `json:"inputs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Ref != "topic" || body.Inputs["arch"] != "arm64" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"No ref found for: ` + body.Ref + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"workflow_run_id":950,"html_url":"https://github.com/acme/app/actions/runs/950"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	ca, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	d := harness.StartDaemonWithEnv(t, combineBin, []string{
		"COMBINE_BOOTSTRAP_ADMINS=kazw",
		"COMBINE_UPSTREAM_ALLOWED_HOSTS=github.com,127.0.0.1",
		"COMBINE_UPSTREAM_ALLOW_PRIVATE=true",
		"COMBINE_UPSTREAM_CA_CERT=" + ca,
		"COMBINE_UPSTREAM_TOKEN_DIR=" + dir,
		"COMBINE_UPSTREAM_GITHUB_API_URL=" + srv.URL,
	})
	admin := d.APIClient(t, "kazw")
	setTokenFiles(t, admin, "acme="+tokenFile)
	expect := func(c *harness.APIClient, want int, method, path string, body any) string {
		t.Helper()
		resp := c.DoRequest(t, method, path, body)
		defer resp.Body.Close()
		var raw json.RawMessage
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, raw)
		}
		return string(raw)
	}
	admin.CreateRepo(t, "app", false)
	expect(admin, http.StatusOK, "PATCH", "/api/v1/repos/app/upstream", map[string]any{"upstream_url": "https://github.com/acme/app"})
	// lead may write, flow (Flow's service identity) may only read.
	expect(admin, http.StatusOK, "PUT", "/api/v1/policy", map[string]any{"combine": []map[string]any{
		{"repo": "app", "principals": []string{"lead"}, "capabilities": []string{"repo:read", "repo:write"}},
		{"repo": "app", "principals": []string{"flow"}, "capabilities": []string{"repo:read"}},
	}})

	cli := func(user string, args ...string) (string, error) {
		f := filepath.Join(dir, user+".token")
		if err := os.WriteFile(f, []byte(d.SignJWT("uuid-"+user, user, user, "user")), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(combineBin, append(append([]string{"ci"}, args...), "--server-url", "http://"+d.HTTPAddr, "--token-file", f)...)
		cmd.Env = scrubbedEnviron()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	out, err := cli("flow", "checks", "app", "--pr", "7")
	if err != nil || !strings.Contains(out, "2 checks, 1 passed, 1 failed") || !strings.Contains(out, "900") {
		t.Fatalf("ci checks: %v\n%s", err, out)
	}
	out, err = cli("flow", "checks", "app", "--sha", sha, "--json")
	if err != nil || !strings.Contains(out, `"job_id": "2"`) {
		t.Fatalf("ci checks --json: %v\n%s", err, out)
	}

	out, err = cli("flow", "logs", "app", "--job", "2")
	if err != nil || !strings.Contains(out, "--- FAIL: TestBroken (0.00s)\n") || !strings.Contains(out, "##[error]Process completed") ||
		strings.Contains(out, "setup error") || strings.Contains(out, "Post job") || strings.Contains(out, "\x1b[") || strings.Contains(out, "2026-12-16T") {
		t.Fatalf("ci logs: %v\n%s", err, out)
	}
	out, err = cli("flow", "logs", "app", "--job", "2", "--json")
	var logRes struct {
		Excerpt   []string `json:"excerpt"`
		Truncated bool     `json:"truncated"`
	}
	if err != nil || json.Unmarshal([]byte(out), &logRes) != nil || len(logRes.Excerpt) == 0 || logRes.Truncated {
		t.Fatalf("ci logs --json: %v\n%s", err, out)
	}
	if out, err := cli("flow", "logs", "app", "--job", "2", "--full"); err != nil || out != jobLog {
		t.Fatalf("ci logs --full: %v\n%q", err, out)
	}
	mu.Lock()
	for _, auth := range logAuth {
		if auth != "" {
			t.Errorf("the log download got the token")
		}
	}
	mu.Unlock()

	// Re-runs need repo:write, a finished run, and stop after two.
	if out, err := cli("flow", "rerun", "app", "--run", "900"); err == nil || !strings.Contains(out, "403") {
		t.Fatalf("flow re-ran: %v\n%s", err, out)
	}
	if out, err := cli("lead", "rerun", "app", "--run", "901"); err == nil || !strings.Contains(out, "409") {
		t.Fatalf("re-ran a running run: %v\n%s", err, out)
	}
	for i := 1; i <= 2; i++ {
		if out, err := cli("lead", "rerun", "app", "--run", "900"); err != nil || !strings.Contains(out, fmt.Sprintf("re-run %d of 2", i)) {
			t.Fatalf("rerun %d: %v\n%s", i, err, out)
		}
	}
	if out, err := cli("lead", "rerun", "app", "--run", "900"); err == nil || !strings.Contains(out, "409") || !strings.Contains(out, "limit") {
		t.Fatalf("third rerun: %v\n%s", err, out)
	}
	mu.Lock()
	if reruns != 2 {
		t.Errorf("GitHub got %d re-runs, want 2", reruns)
	}
	mu.Unlock()

	// Cancelling needs repo:write and a run that has not finished.
	if out, err := cli("flow", "cancel", "app", "--run", "901"); err == nil || !strings.Contains(out, "403") {
		t.Fatalf("flow cancelled a run: %v\n%s", err, out)
	}
	if out, err := cli("lead", "cancel", "app", "--run", "901"); err != nil || out != "cancelling run 901\n" {
		t.Fatalf("cancel: %v\n%s", err, out)
	}
	if out, err := cli("lead", "cancel", "app", "--run", "901", "--force"); err != nil || out != "force-cancelling run 901\n" {
		t.Fatalf("cancel --force: %v\n%s", err, out)
	}
	if out, err := cli("lead", "cancel", "app", "--run", "900"); err == nil || !strings.Contains(out, "409") || !strings.Contains(out, "run already finished") {
		t.Fatalf("cancel of a finished run: %v\n%s", err, out)
	}
	if out, err := cli("lead", "cancel", "app", "--run", "999"); err == nil || !strings.Contains(out, "404") {
		t.Fatalf("cancel of an unknown run: %v\n%s", err, out)
	}

	// Starting a workflow needs repo:write and reports the run.
	if out, err := cli("flow", "dispatch", "app", "check.yml", "--ref", "topic"); err == nil || !strings.Contains(out, "403") {
		t.Fatalf("flow started a workflow: %v\n%s", err, out)
	}
	if out, err := cli("lead", "dispatch", "app", "check.yml", "--ref", "topic", "--input", "arch=arm64"); err != nil ||
		!strings.Contains(out, "run 950") || !strings.Contains(out, "https://github.com/acme/app/actions/runs/950") {
		t.Fatalf("dispatch: %v\n%s", err, out)
	}
	if out, err := cli("lead", "dispatch", "app", "check.yml", "--ref", "none"); err == nil || !strings.Contains(out, "422") || !strings.Contains(out, "No ref found for: none") {
		t.Fatalf("dispatch on an unknown ref: %v\n%s", err, out)
	}
	if out, err := cli("lead", "dispatch", "app", "missing.yml", "--ref", "topic"); err == nil || !strings.Contains(out, "404") {
		t.Fatalf("dispatch of a missing workflow: %v\n%s", err, out)
	}

	// A repository without a GitHub upstream.
	admin.CreateRepo(t, "local", false)
	expect(admin, http.StatusBadRequest, "GET", "/api/v1/repos/local/ci/checks?pr=7", nil)
}
