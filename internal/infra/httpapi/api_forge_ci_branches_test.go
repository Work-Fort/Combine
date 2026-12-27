package web

import (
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

// bot is limited to feature branches, ops may also write the default branch, and
// kazw has the pattern "*".
func TestForgeCIBranchLimits(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	settings := forgetest.FixtureSettings()
	trunk := *settings.DefaultBranch
	f.Put(ref, settings, forgetest.FixtureRules())
	f.PutWorkflow(ref, "check.yml", &domain.ForgeRun{ID: 77})
	f.PutRefs(ref, "refs/heads/feat/x", "refs/heads/"+trunk, "refs/tags/v1", "refs/tags/feat/tag",
		"refs/heads/feat/both", "refs/tags/feat/both")
	runs := map[string]int64{"feat/x": 1, trunk: 2, "v1": 3, "feat/tag": 4, "feat/both": 5, "feat/gone": 6, "": 7}
	for name, id := range runs {
		f.PutRun(ref, domain.ForgeRun{ID: id, HeadSHA: ciTestSHA, HeadRef: name, Status: "completed", Conclusion: "failure"})
		f.PutRun(ref, domain.ForgeRun{ID: 10 + id, HeadSHA: ciTestSHA, HeadRef: name, Status: "in_progress"})
	}

	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.Default())
	expect := func(want int, user, method, path, body, contains string) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s %s = %d, want %d containing %q: %s", user, method, path, body, w.Code, want, contains, w.Body.String())
		}
	}
	expect(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot", "ops"], "capabilities": ["repo:write"], "branches": ["feat/*"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:write"], "branches": ["`+trunk+`", "dead*"]},
		{"repo": "org/*", "principals": ["kazw"], "capabilities": ["repo:write"], "branches": ["*"]},
	]}`, "")
	expect(201, "root", "POST", "/repos", `{"name":"org/app"}`, "")
	expect(200, "root", "PATCH", "/repos/org/app/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")
	expect(200, "root", "PUT", "/settings/ci_max_reruns", `{"value":"10"}`, "")

	const limited = "limited to branches"
	dispatch := func(want int, user, gitRef, sent string) {
		t.Helper()
		before := len(f.Dispatches(ref))
		body, contains := "", limited
		if gitRef != "" {
			body = `{"ref":"` + gitRef + `"}`
		}
		if want == 202 {
			contains = `"run_id":77`
		}
		expect(want, user, "POST", "/repos/org/app/ci/workflows/check.yml/dispatch", body, contains)
		var got []string
		for _, d := range f.Dispatches(ref)[before:] {
			got = append(got, d.Ref)
		}
		if want == 202 && !slices.Equal(got, []string{sent}) || want != 202 && len(got) != 0 {
			t.Errorf("%s started %q for %q, want %q", user, got, gitRef, sent)
		}
	}
	dispatch(202, "bot", "feat/x", "refs/heads/feat/x")
	dispatch(202, "bot", "refs/heads/feat/x", "refs/heads/feat/x")
	// The forge gets the name of a branch, even if there is only a tag.
	dispatch(202, "bot", "feat/tag", "refs/heads/feat/tag")
	for _, bad := range []string{
		"", trunk, "refs/heads/" + trunk, "v1", "refs/tags/v1", "refs/tags/feat/tag", "tags/feat/tag", ciTestSHA, "HEAD",
		"feat/../" + trunk, "feat/x~1", "feat/x^{commit}", "feat/x@{1}", "feat/x:y", "feat/ x", "refs/heads/", "refs/heads/refs/tags/v1", "refs/pull/1/head",
	} {
		dispatch(403, "bot", bad, "")
	}
	dispatch(202, "ops", "", "refs/heads/"+trunk)
	dispatch(202, "ops", trunk, "refs/heads/"+trunk)
	// Its pattern matches, but this can also be a commit.
	dispatch(403, "ops", "deadbeef", "")
	dispatch(202, "ops", "refs/heads/deadbeef", "refs/heads/deadbeef")
	for _, any := range []string{"v1", "refs/tags/v1", trunk, "feat/x"} {
		dispatch(202, "kazw", any, any)
	}
	dispatch(202, "kazw", "", trunk)

	paths := map[string]func(string) string{
		"rerun": func(name string) string {
			return "/repos/org/app/ci/runs/" + string(rune('0'+runs[name])) + "/rerun-failed"
		},
		"cancel": func(name string) string { return "/repos/org/app/ci/runs/1" + string(rune('0'+runs[name])) + "/cancel" },
	}
	for action, path := range paths {
		expect(202, "bot", "POST", path("feat/x"), "", "")
		for _, bad := range []string{trunk, "v1", "feat/tag", "feat/both", "feat/gone", ""} {
			before := len(f.Reruns(ref)) + len(f.Cancels(ref))
			expect(403, "bot", "POST", path(bad), "", limited)
			if after := len(f.Reruns(ref)) + len(f.Cancels(ref)); after != before {
				t.Errorf("a refused %s of %q reached the forge", action, bad)
			}
		}
		expect(202, "ops", "POST", path(trunk), "", "")
		for _, any := range []string{trunk, "v1", ""} {
			expect(202, "kazw", "POST", path(any), "", "")
		}
	}
	expect(404, "bot", "POST", "/repos/org/app/ci/runs/999/cancel", "", "999")
}
