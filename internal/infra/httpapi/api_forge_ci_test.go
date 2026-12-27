package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/github"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

const ciTestSHA = "0123456789abcdef0123456789abcdef01234567"

func ciTestLog() []byte {
	var b strings.Builder
	at := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	line := func(sec int, text string) {
		fmt.Fprintf(&b, "%s %s\n", at.Add(time.Duration(sec)*time.Second).Format("2006-01-02T15:04:05.0000000Z"), text)
	}
	line(0, "##[group]Set up job")
	line(0, "error-prone setup noise that is not in the failed step")
	for i := range 40 {
		line(2, fmt.Sprintf("=== RUN TestOK%d", i))
	}
	line(3, "\x1b[31m--- FAIL: TestBroken (0.00s)\x1b[0m")
	line(3, "    broken_test.go:12: got 1, want 2")
	for i := range 40 {
		line(3, fmt.Sprintf("trailing output %d", i))
	}
	line(4, "##[error]Process completed with exit code 1.")
	line(6, "Post job cleanup.")
	return []byte(b.String())
}

func TestForgeCIAPI(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
	f.PutPullRequest(ref, 7, ciTestSHA)
	f.PutChecks(ref, ciTestSHA, []domain.ForgeCheck{
		{Name: "lint", State: "success", Status: "completed", Conclusion: "success", CheckID: 1, RunID: 900, JobID: 1},
		{Name: "test", State: "failure", Status: "completed", Conclusion: "failure", CheckID: 2, RunID: 900, JobID: 2},
		{Name: "e2e", State: "pending", Status: "in_progress", CheckID: 3, RunID: 901, JobID: 3},
	})
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	at := func(sec int) *time.Time { v := t0.Add(time.Duration(sec) * time.Second); return &v }
	f.PutJob(ref, domain.ForgeJob{ID: 2, RunID: 900, Name: "test", Status: "completed", Conclusion: "failure", HeadSHA: ciTestSHA, Steps: []domain.ForgeJobStep{
		{Number: 1, Name: "Set up job", Status: "completed", Conclusion: "success", StartedAt: at(0), CompletedAt: at(1)},
		{Number: 2, Name: "Test", Status: "completed", Conclusion: "failure", StartedAt: at(2), CompletedAt: at(4)},
		{Number: 3, Name: "Post", Status: "completed", Conclusion: "success", StartedAt: at(5), CompletedAt: at(6)},
	}}, ciTestLog())
	f.PutRun(ref, domain.ForgeRun{ID: 900, HeadSHA: ciTestSHA, Status: "completed", Conclusion: "failure"})
	f.PutRun(ref, domain.ForgeRun{ID: 901, HeadSHA: ciTestSHA, Status: "in_progress"})

	st := openTestStore(t)
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.Default())
	do := func(user, method, path, body, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	expect := func(want int, user, method, path, contains string) string {
		t.Helper()
		w := do(user, method, path, "", "")
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body.String())
		}
		return w.Body.String()
	}

	// bot may write org/*, ops (Flow) may only read it, kazw has no access.
	if w := do("root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "repo:write"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read"]},
	]}`, ""); w.Code != http.StatusOK {
		t.Fatalf("policy: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{"name":"org/app"}`, `{"name":"org/local"}`} {
		if w := do("root", "POST", "/repos", body, ""); w.Code != http.StatusCreated {
			t.Fatalf("create repo: %d %s", w.Code, w.Body.String())
		}
	}
	if w := do("root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, ""); w.Code != http.StatusOK {
		t.Fatalf("upstream: %d %s", w.Code, w.Body.String())
	}

	// Checks: repo:read, by sha or pull request.
	resp := expect(200, "ops", "GET", "/repos/org/app/ci/checks?pr=7", `"sha":"`+ciTestSHA+`"`)
	var checks combinev1.ListCiChecksResponse
	if err := wire.Unmarshal([]byte(resp), &checks); err != nil {
		t.Fatal(err)
	}
	if checks.Pr != 7 || checks.Upstream != "github.com/acme/app" || len(checks.Checks) != 3 ||
		!proto.Equal(checks.Summary, &combinev1.CiCheckSummary{Total: 3, Passed: 1, Failed: 1, Pending: 1}) {
		t.Errorf("checks = %s", resp)
	}
	expect(200, "bot", "GET", "/repos/org/app/ci/checks?sha="+ciTestSHA, `"job_id":"2"`)
	expect(403, "kazw", "GET", "/repos/org/app/ci/checks?sha="+ciTestSHA, "forbidden")
	expect(400, "ops", "GET", "/repos/org/app/ci/checks", "either a commit sha or a pull request")
	expect(400, "ops", "GET", "/repos/org/app/ci/checks?sha="+ciTestSHA+"&pr=7", "either")
	expect(400, "ops", "GET", "/repos/org/app/ci/checks?sha=main", "not a commit sha")
	expect(400, "ops", "GET", "/repos/org/app/ci/checks?pr=x", "positive")
	expect(400, "ops", "GET", "/repos/org/local/ci/checks?pr=7", "no GitHub upstream_url")
	expect(404, "ops", "GET", "/repos/org/none/ci/checks?pr=7", "")
	expect(404, "ops", "GET", "/repos/org/app/ci/checks?pr=8", "not found on the forge")

	// Logs: plain text by default, cut to the failed step's failures.
	w := do("ops", "GET", "/repos/org/app/ci/jobs/2/log", "", "")
	text := w.Body.String()
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Header().Get("X-Combine-Log-Truncated") != "" {
		t.Errorf("log = %d %v", w.Code, w.Header())
	}
	for _, want := range []string{"--- FAIL: TestBroken", "broken_test.go:12", "=== RUN TestOK25", "trailing output 13", "trailing output 25", "##[error]Process completed"} {
		if !strings.Contains(text, want) {
			t.Errorf("log lacks %q:\n%s", want, text)
		}
	}
	for _, unwanted := range []string{"error-prone setup", "=== RUN TestOK24\n", "trailing output 14\n", "Post job cleanup", "\x1b[", "2026-12-16T"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("log holds %q:\n%s", unwanted, text)
		}
	}
	w = do("ops", "GET", "/repos/org/app/ci/jobs/2/log", "", "application/json")
	var logRes combinev1.CiJobLog
	if err := wire.Unmarshal(w.Body.Bytes(), &logRes); err != nil || w.Code != 200 {
		t.Fatalf("json log: %d %v %s", w.Code, err, w.Body.String())
	}
	if logRes.Job.Id != 2 || len(logRes.Steps) != 3 || logRes.Truncated || logRes.Full || logRes.Log != text ||
		len(logRes.Excerpt) == 0 || len(logRes.Excerpt) > 40 || !strings.Contains(strings.Join(logRes.Excerpt, "\n"), "--- FAIL: TestBroken") {
		t.Errorf("json log = %s", w.Body.String())
	}
	w = do("ops", "GET", "/repos/org/app/ci/jobs/2/log?full=true", "", "")
	if w.Code != 200 || w.Body.String() != string(ciTestLog()) {
		t.Errorf("full log = %d %q", w.Code, w.Body.String())
	}
	expect(403, "kazw", "GET", "/repos/org/app/ci/jobs/2/log", "forbidden")
	expect(404, "ops", "GET", "/repos/org/app/ci/jobs/99/log", "not found on the forge")
	expect(400, "ops", "GET", "/repos/org/app/ci/jobs/2/log?full=maybe", "full")

	// Re-runs: repo:write, refused while running, at most two per commit by default.
	expect(403, "ops", "POST", "/repos/org/app/ci/runs/900/rerun-failed", "forbidden")
	expect(403, "kazw", "POST", "/repos/org/app/ci/runs/900/rerun-failed", "forbidden")
	expect(409, "bot", "POST", "/repos/org/app/ci/runs/901/rerun-failed", "in progress")
	f.SetRerunError(ref, &domain.ForgePermissionError{Permission: "actions:write"})
	expect(424, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", "actions:write")
	f.SetRerunError(ref, nil)
	expect(202, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":1`)
	expect(202, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":2`)
	resp = expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":2`)
	if !strings.Contains(resp, `"max_reruns":2`) {
		t.Errorf("limit response = %s", resp)
	}
	if got := f.Reruns(ref); len(got) != 2 {
		t.Errorf("forge re-runs = %v, want 2 (the refused one does not count)", got)
	}
	repo, err := st.GetRepoByName(t.Context(), "org/app")
	if err != nil {
		t.Fatal(err)
	}
	if n, _, err := st.CountForgeCIReruns(t.Context(), repo.ID, ciTestSHA); err != nil || n != 2 {
		t.Errorf("recorded re-runs = %d, %v", n, err)
	}

	// Administrators change the limit, which applies at once.
	setLimit := func(want int, user, value string) {
		t.Helper()
		if w := do(user, "PUT", "/settings/ci_max_reruns", `{"value":"`+value+`"}`, ""); w.Code != want {
			t.Errorf("%s sets ci_max_reruns to %s = %d, want %d: %s", user, value, w.Code, want, w.Body.String())
		}
	}
	setLimit(403, "bot", "3")
	setLimit(400, "root", "11")
	setLimit(400, "root", "-1")
	expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"max_reruns":2`)
	setLimit(200, "root", "3")
	resp = expect(202, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":3`)
	if !strings.Contains(resp, `"max_reruns":3`) {
		t.Errorf("re-run with a raised limit = %s", resp)
	}
	expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"max_reruns":3`)

	// When re-runs overlap and the forge refuses the earlier one, its sequence
	// number is freed while the later ones stay. The next re-run still
	// succeeds, and the limit still counts the recorded re-runs.
	if err := st.DeleteForgeCIRerun(t.Context(), repo.ID, ciTestSHA, 1); err != nil {
		t.Fatal(err)
	}
	expect(202, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":3`)
	expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"reruns":3`)

	setLimit(200, "root", "0")
	expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/rerun-failed", `"max_reruns":0`)
	if got := f.Reruns(ref); len(got) != 4 {
		t.Errorf("forge re-runs = %v, want 4", got)
	}

	// Missing token permissions name the permission, as 424.
	f.DenyCI(ref, "actions:read")
	expect(424, "ops", "GET", "/repos/org/app/ci/jobs/2/log", "actions:read")
	expect(424, "ops", "GET", "/repos/org/app/ci/checks?pr=7", "actions:read")
}

func TestForgeCIErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{domain.ErrForgeTokenUnavailable, http.StatusFailedDependency},
		{fmt.Errorf("%w: x", domain.ErrForgeAccessDenied), http.StatusFailedDependency},
		{domain.Unsupported("fake", "CI"), http.StatusNotImplemented},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("boom"), http.StatusBadGateway},
	} {
		w := httptest.NewRecorder()
		writeForgeCIError(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), tc.err)
		if w.Code != tc.want {
			t.Errorf("%v = %d, want %d", tc.err, w.Code, tc.want)
		}
	}
}

// TestForgeUnavailable checks that CI and pull request errors say when the
// forge itself failed, without its response body.
func TestForgeUnavailable(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter, *http.Request, error){"ci": writeForgeCIError, "pr": writeForgePRError} {
		for _, tc := range []struct {
			status int
			want   string
		}{
			{503, `"error":"GitHub answered 503 Service Unavailable; try again shortly"`},
			{500, `"error":"GitHub answered 500 Internal Server Error; try again shortly"`},
			{520, `"error":"GitHub answered 520; try again shortly"`},
			{418, `request failed"`},
		} {
			w := httptest.NewRecorder()
			err := fmt.Errorf("wrapped: %w", &github.StatusError{Status: tc.status, Message: "secret body"})
			write(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), err)
			if body := w.Body.String(); w.Code != http.StatusBadGateway || !strings.Contains(body, tc.want) || strings.Contains(body, "secret") {
				t.Errorf("%s: %d = %d %s, want 502 with %s", name, tc.status, w.Code, body, tc.want)
			}
		}
	}
}
