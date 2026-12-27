package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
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

func TestForgeCIDispatchAPI(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	settings := forgetest.FixtureSettings()
	f.Put(ref, settings, forgetest.FixtureRules())
	f.PutWorkflow(ref, "check.yml", &domain.ForgeRun{ID: 77, HTMLURL: "https://github.com/acme/app/actions/runs/77"})
	f.PutWorkflow(ref, "unnamed.yaml", nil)

	var logs bytes.Buffer
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.New(&logs))
	expect := func(want int, user, method, path, body, contains string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body.String())
		}
		return w.Body.String()
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "repo:write"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read"]},
	]}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/local"}`, "")
	expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")

	const path = "/repos/org/app/ci/workflows/check.yml/dispatch"
	expect(403, "ops", "POST", path, "", "forbidden")
	expect(403, "kazw", "POST", path, "", "forbidden")
	if got := f.Dispatches(ref); len(got) != 0 {
		t.Fatalf("refused callers started %v", got)
	}

	resp := expect(202, "bot", "POST", path, `{"ref":"topic","inputs":{"arch":"s3cret-value","count":2,"fast":true}}`, `"run_id":77`)
	if !strings.Contains(resp, `"html_url":"https://github.com/acme/app/actions/runs/77"`) || strings.Contains(resp, `"note"`) {
		t.Errorf("response = %s", resp)
	}
	expect(202, "bot", "POST", path, "", `"ref":"`+*settings.DefaultBranch+`"`)
	resp = expect(202, "bot", "POST", "/repos/org/app/ci/workflows/unnamed.yaml/dispatch", `{"ref":"topic"}`, "do not start it again")
	if strings.Contains(resp, "run_id") {
		t.Errorf("unidentified run = %s", resp)
	}
	want := []domain.ForgeDispatch{
		{Workflow: "check.yml", Ref: "topic", Inputs: map[string]string{"arch": "s3cret-value", "count": "2", "fast": "true"}},
		{Workflow: "check.yml", Ref: *settings.DefaultBranch},
		{Workflow: "unnamed.yaml", Ref: "topic"},
	}
	if got := f.Dispatches(ref); !reflect.DeepEqual(got, want) {
		t.Errorf("dispatches = %+v, want %+v", got, want)
	}

	expect(404, "bot", "POST", "/repos/org/app/ci/workflows/none.yml/dispatch", `{"ref":"topic"}`, "none.yml")
	expect(404, "bot", "POST", "/repos/org/none/ci/workflows/check.yml/dispatch", "", "")
	expect(400, "bot", "POST", "/repos/org/local/ci/workflows/check.yml/dispatch", "", "no GitHub upstream_url")
	expect(400, "bot", "POST", "/repos/org/app/ci/workflows/123/dispatch", "", "not a workflow file name")
	expect(400, "bot", "POST", path, `{"branch":"x"}`, "unknown field")
	for _, v := range []string{"null", "{}", "[]"} {
		expect(400, "bot", "POST", path, `{"inputs":{"a":`+v+`}}`, "strings, numbers or booleans")
	}
	f.SetDispatchError(ref, fmt.Errorf("%w: value 's3cret-value' is not allowed", domain.ErrForgeDispatchRejected))
	expect(422, "bot", "POST", path, `{"ref":"topic"}`, "is not allowed")
	f.SetDispatchError(ref, &domain.ForgePermissionError{Permission: "actions:write"})
	expect(http.StatusFailedDependency, "bot", "POST", path, `{"ref":"topic"}`, "actions:write")

	out := logs.String()
	if !strings.Contains(out, "forge_workflow_dispatch") || !strings.Contains(out, "arch") {
		t.Errorf("no audit log of the dispatch: %s", out)
	}
	if strings.Contains(out, "s3cret-value") {
		t.Errorf("an input value was logged: %s", out)
	}
}
