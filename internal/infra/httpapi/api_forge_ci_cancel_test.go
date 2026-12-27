package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestForgeCICancelAPI(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
	f.PutRun(ref, domain.ForgeRun{ID: 900, Status: "completed", Conclusion: "success"})
	f.PutRun(ref, domain.ForgeRun{ID: 901, Status: "in_progress"})

	var logs bytes.Buffer
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.New(&logs))
	expect := func(want int, user, method, path, body, contains string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body.String())
		}
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "repo:write"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read"]},
	]}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/local"}`, "")
	expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")

	const path = "/repos/org/app/ci/runs/901/cancel"
	expect(403, "ops", "POST", path, "", "forbidden")
	expect(403, "kazw", "POST", path, "", "forbidden")
	expect(400, "bot", "POST", path+"?force=maybe", "", "force must be true or false")
	if got := f.Cancels(ref); len(got) != 0 {
		t.Fatalf("refused requests cancelled %v", got)
	}

	logs.Reset()
	expect(202, "bot", "POST", path, "", `"force":false`)
	expect(202, "bot", "POST", path+"?force=true", "", `"force":true`)
	if got, want := f.Cancels(ref), []fake.Cancel{{RunID: 901}, {RunID: 901, Force: true}}; !slices.Equal(got, want) {
		t.Errorf("cancels = %+v, want %+v", got, want)
	}
	for _, want := range []string{"audit=forge_run_cancel", "actor=bot", "repo=org/app", "run_id=901", "force=true"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("audit log lacks %q: %s", want, logs.String())
		}
	}

	expect(409, "bot", "POST", "/repos/org/app/ci/runs/900/cancel", "", "run already finished")
	expect(404, "bot", "POST", "/repos/org/app/ci/runs/999/cancel", "", "999")
	expect(400, "bot", "POST", "/repos/org/app/ci/runs/0/cancel", "", "invalid run id")
	expect(400, "bot", "POST", "/repos/org/app/ci/runs/99999999999999999999/cancel", "", "invalid run id")
	expect(404, "bot", "POST", "/repos/org/none/ci/runs/901/cancel", "", "")
	expect(400, "bot", "POST", "/repos/org/local/ci/runs/901/cancel", "", "no GitHub upstream_url")

	for _, tc := range []struct {
		err      error
		status   int
		contains string
	}{
		{fmt.Errorf("%w: not queued yet", domain.ErrForgeCICancelRejected), http.StatusConflict, "not queued yet"},
		{&domain.ForgePermissionError{Permission: "actions:write"}, http.StatusFailedDependency, "actions:write"},
		{&domain.ForgeUnavailableError{Forge: "GitHub", Status: 503}, http.StatusBadGateway, "GitHub answered 503"},
	} {
		f.SetCancelError(ref, tc.err)
		expect(tc.status, "bot", "POST", path, "", tc.contains)
	}
}
