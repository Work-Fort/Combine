package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestForgePRAPI(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
	for _, pr := range forgetest.FixturePRs(ref) {
		f.PutPR(ref, pr)
	}
	release := forgetest.FixturePRs(ref)[0]
	release.Number, release.SourceBranch, release.TargetBranch = 6, "fix/x", "release/1"
	f.PutPR(ref, release)

	var logs bytes.Buffer
	st := openTestStore(t)
	router := newPolicyRouter(t, st, policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.New(&logs))
	do := func(user, method, path, body string, header ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	expect := func(want int, user, method, path, body, contains string) string {
		t.Helper()
		w := do(user, method, path, body)
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body.String())
		}
		return w.Body.String()
	}

	// bot may do everything; ops only read; kazw may read, and write and
	// merge pull requests into release branches only.
	if w := do("root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["repo:read", "pr:read", "pr:write", "pr:merge"]},
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["repo:read", "pr:read"]},
		{"repo": "org/*", "principals": ["kazw"], "capabilities": ["pr:read"]},
		{"repo": "org/*", "principals": ["kazw"], "capabilities": ["pr:write", "pr:merge"], "branches": ["release/*"]},
	]}`); w.Code != http.StatusOK {
		t.Fatalf("policy: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{"name":"org/app"}`, `{"name":"org/local"}`, `{"name":"other/app"}`} {
		if w := do("root", "POST", "/repos", body); w.Code != http.StatusCreated {
			t.Fatalf("create repo: %d %s", w.Code, w.Body.String())
		}
	}
	for _, name := range []string{"org/app", "other/app"} {
		if w := do("root", "PATCH", "/repos/"+name+"/upstream", `{"upstream_url":"https://github.com/acme/app"}`); w.Code != http.StatusOK {
			t.Fatalf("upstream: %d %s", w.Code, w.Body.String())
		}
	}

	// Reads: pr:read.
	resp := expect(200, "ops", "GET", "/repos/org/app/upstream/prs", "", `"state":"open"`)
	var list combinev1.ListUpstreamPullRequestsResponse
	if err := wire.Unmarshal([]byte(resp), &list); err != nil || len(list.PullRequests) != 4 || list.Upstream != "github.com/acme/app" || list.Repo != "org/app" {
		t.Errorf("list = %s (%v)", resp, err)
	}
	expect(200, "ops", "GET", "/repos/org/app/upstream/prs?state=all", "", `"number":"4"`)
	expect(400, "ops", "GET", "/repos/org/app/upstream/prs?state=merged", "", `"code":"invalid_request"`)
	expect(403, "ops", "GET", "/repos/other/app/upstream/prs", "", `"code":"forbidden"`)
	resp = expect(200, "kazw", "GET", "/repos/org/app/upstream/prs/1", "", `"head_sha":"`+forgetest.PRHeadSHA+`"`)
	var pr combinev1.UpstreamPullRequest
	if err := wire.Unmarshal([]byte(resp), &pr); err != nil || pr.Number != 1 || pr.SourceBranch != "feature/a" || pr.TargetBranch != "main" || pr.HeadRepo != "acme/app" {
		t.Errorf("get = %s (%v)", resp, err)
	}
	expect(404, "ops", "GET", "/repos/org/app/upstream/prs/99", "", `"code":"not_found"`)
	expect(404, "ops", "GET", "/repos/org/none/upstream/prs/1", "", `"code":"not_found"`)
	expect(400, "ops", "GET", "/repos/org/local/upstream/prs/1", "", "no GitHub upstream_url")

	// Reviews: pr:write on the target branch; singular /review.
	approve := `{"event":"approve","head_sha":"` + forgetest.PRHeadSHA + `"}`
	expect(403, "ops", "POST", "/repos/org/app/upstream/prs/1/review", approve, `"code":"forbidden"`)
	expect(403, "kazw", "POST", "/repos/org/app/upstream/prs/1/review", approve, "pr:write on branch")
	expect(400, "bot", "POST", "/repos/org/app/upstream/prs/1/review", `{"event":"comment"}`, `"code":"invalid_request"`)
	expect(400, "bot", "POST", "/repos/org/app/upstream/prs/1/review", `{"event":`, "invalid JSON")
	resp = expect(409, "bot", "POST", "/repos/org/app/upstream/prs/1/review", `{"event":"approve","head_sha":"`+forgetest.PROtherHeadSHA+`"}`, `"code":"head_sha_mismatch"`)
	if !strings.Contains(resp, `"head_sha":"`+forgetest.PRHeadSHA+`"`) {
		t.Errorf("mismatch response lacks the actual head: %s", resp)
	}
	expect(200, "bot", "POST", "/repos/org/app/upstream/prs/1/review", approve, `"state":"APPROVED"`)
	expect(200, "kazw", "POST", "/repos/org/app/upstream/prs/6/review", `{"event":"COMMENT","body":"Looks fine"}`, `"state":"COMMENTED"`)
	if got := f.PRReviews(ref, 1); len(got) != 1 || got[0].Event != "APPROVE" {
		t.Errorf("forge reviews = %+v", got)
	}

	// Updates: pr:write on the target branch, and on the new one.
	expect(403, "ops", "PATCH", "/repos/org/app/upstream/prs/6", `{"title":"New"}`, `"code":"forbidden"`)
	expect(403, "kazw", "PATCH", "/repos/org/app/upstream/prs/1", `{"base":"release/1"}`, `pr:write on branch \"main\"`)
	expect(403, "kazw", "PATCH", "/repos/org/app/upstream/prs/6", `{"base":"main"}`, `pr:write on branch \"main\"`)
	expect(400, "bot", "PATCH", "/repos/org/app/upstream/prs/6", ``, `"code":"invalid_request"`)
	expect(400, "bot", "PATCH", "/repos/org/app/upstream/prs/6", `{"on_behalf_of":"flow"}`, "base, title or body is required")
	expect(400, "bot", "PATCH", "/repos/org/app/upstream/prs/6", `{"base":"refs/heads/main"}`, `"code":"invalid_request"`)
	expect(400, "bot", "PATCH", "/repos/org/app/upstream/prs/3", `{"base":"release/1"}`, `"code":"invalid_request"`)
	expect(404, "bot", "PATCH", "/repos/org/app/upstream/prs/99", `{"title":"New"}`, `"code":"not_found"`)
	resp = expect(200, "kazw", "PATCH", "/repos/org/app/upstream/prs/6", `{"base":"release/2","title":"New","on_behalf_of":"trail-lead"}`, `"target_branch":"release/2"`)
	pr.Reset()
	if err := wire.Unmarshal([]byte(resp), &pr); err != nil || pr.Number != 6 || pr.Title != "New" || pr.Body != "Body of Open" {
		t.Errorf("update = %s (%v)", resp, err)
	}
	expect(200, "kazw", "PATCH", "/repos/org/app/upstream/prs/6", `{"body":""}`, `"title":"New"`)
	if got := f.PR(ref, 6); got.Body != "" || got.TargetBranch != "release/2" {
		t.Errorf("updated PR = %+v", got)
	}
	if text := logs.String(); !strings.Contains(text, "on_behalf_of=trail-lead") {
		t.Errorf("audit log lacks the update's actor: %s", text)
	}

	// Merges: pr:merge on the target branch.
	merge := func(head, extra string) string {
		return `{"head_sha":"` + head + `"` + extra + `}`
	}
	expect(403, "ops", "POST", "/repos/org/app/upstream/prs/1/merge", merge(forgetest.PRHeadSHA, ""), `"code":"forbidden"`)
	expect(403, "kazw", "POST", "/repos/org/app/upstream/prs/1/merge", merge(forgetest.PRHeadSHA, ""), "pr:merge on branch")
	expect(400, "bot", "POST", "/repos/org/app/upstream/prs/1/merge", `{}`, "head_sha is required")
	expect(400, "bot", "POST", "/repos/org/app/upstream/prs/1/merge", merge(forgetest.PRHeadSHA, `,"merge_method":"squash"`), `"code":"merge_method_not_allowed"`)
	expect(409, "bot", "POST", "/repos/org/app/upstream/prs/2/merge", merge(forgetest.PROtherHeadSHA, ""), `"code":"not_mergeable"`)
	expect(409, "bot", "POST", "/repos/org/app/upstream/prs/1/merge", merge(forgetest.PROtherHeadSHA, ""), `"code":"head_sha_mismatch"`)
	resp = expect(409, "bot", "POST", "/repos/org/app/upstream/prs/4/merge", merge(forgetest.PRHeadSHA, ""), `"code":"head_sha_mismatch"`)
	if !strings.Contains(resp, forgetest.PRMergedSHA) {
		t.Errorf("merged-elsewhere response lacks the actual head: %s", resp)
	}
	expect(200, "bot", "POST", "/repos/org/app/upstream/prs/4/merge", merge(forgetest.PRMergedSHA, ""), `"already_merged":true`)

	w := do("bot", "POST", "/repos/org/app/upstream/prs/1/merge", merge(forgetest.PRHeadSHA, `,"delete_branch":true,"commit_title":"Bump x"`), "X-WorkFort-Actor", "  combine-lead\n")
	var out combinev1.MergeUpstreamPullRequestResponse
	if err := wire.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatalf("merge: %d %s", w.Code, w.Body.String())
	}
	if !out.Merged || out.AlreadyMerged || out.MergeMethod != "merge" || !out.BranchDeleted || out.Number != 1 || out.TargetBranch != "main" || out.Repo != "org/app" {
		t.Errorf("merge = %s", w.Body.String())
	}
	if got := f.PRMerges(ref, 1); len(got) != 1 || got[0].CommitTitle != "Bump x" {
		t.Errorf("forge merges = %+v", got)
	}
	if text := logs.String(); !strings.Contains(text, "on_behalf_of=combine-lead") || !strings.Contains(text, "actor_name=bot") {
		t.Errorf("audit log lacks the header actor: %s", text)
	}
	// The body's on_behalf_of wins over the header.
	do("kazw", "POST", "/repos/org/app/upstream/prs/6/merge", merge(forgetest.PRHeadSHA, `,"on_behalf_of":"flow"`), "X-WorkFort-Actor", "ignored")
	if text := logs.String(); !strings.Contains(text, "on_behalf_of=flow") || strings.Contains(text, "ignored") {
		t.Errorf("audit log: %s", text)
	}

	// Closes: pr:write on the target branch; merged ones are refused.
	resp = expect(409, "bot", "POST", "/repos/org/app/upstream/prs/1/close", `{}`, `"code":"already_merged"`)
	if !strings.Contains(resp, `"merge_sha":"`+out.Sha+`"`) {
		t.Errorf("already merged response lacks merge_sha: %s", resp)
	}
	expect(403, "kazw", "POST", "/repos/org/app/upstream/prs/5/close", ``, "pr:write on branch")
	expect(200, "bot", "POST", "/repos/org/app/upstream/prs/5/close", ``, `"state":"closed"`)
	expect(200, "bot", "POST", "/repos/org/app/upstream/prs/3/close", `{"comment":"Stale"}`, `"state":"closed"`)
	if got := f.PRComments(ref, 3); len(got) != 1 || got[0] != "Stale" {
		t.Errorf("comments = %q", got)
	}

	// Missing token permissions are 424.
	f.DenyPRs(ref, "pull_requests:write")
	expect(424, "bot", "PATCH", "/repos/org/app/upstream/prs/2", `{"title":"New"}`, `"code":"forge_access_denied"`)
	expect(424, "bot", "POST", "/repos/org/app/upstream/prs/2/close", `{}`, `"code":"forge_access_denied"`)
}

func TestForgePRErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
		code string
	}{
		{backend.ErrForgePRForbidden, http.StatusForbidden, "forbidden"},
		{&domain.ForgePRHeadMismatchError{Expected: "a", Actual: "b"}, http.StatusConflict, "head_sha_mismatch"},
		{&domain.ForgePRAlreadyMergedError{MergeSHA: "c"}, http.StatusConflict, "already_merged"},
		{fmt.Errorf("%w: x", domain.ErrForgePRNotMergeable), http.StatusConflict, "not_mergeable"},
		{domain.ErrForgePRMergeMethodNotAllowed, http.StatusBadRequest, "merge_method_not_allowed"},
		{domain.ErrInvalidForgePRRequest, http.StatusBadRequest, "invalid_request"},
		{domain.ErrForgeTokenUnavailable, http.StatusFailedDependency, "forge_access_denied"},
		{&domain.ForgePermissionError{Permission: "pull_requests:write"}, http.StatusFailedDependency, "forge_access_denied"},
		{domain.ErrForgeNotFound, http.StatusNotFound, "not_found"},
		{domain.Unsupported("fake", "upstream pull requests"), http.StatusNotImplemented, "unsupported"},
		{context.DeadlineExceeded, http.StatusGatewayTimeout, "timeout"},
		{errors.New("boom"), http.StatusBadGateway, "forge_error"},
	} {
		w := httptest.NewRecorder()
		writeForgePRError(w, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil), tc.err)
		if w.Code != tc.want || !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%v = %d %s, want %d %s", tc.err, w.Code, w.Body.String(), tc.want, tc.code)
		}
	}
	if got := cleanOnBehalfOf(" a\x00b " + strings.Repeat("x", 200)); len(got) != maxOnBehalfOf || !strings.HasPrefix(got, "ab") {
		t.Errorf("cleanOnBehalfOf = %q", got)
	}
}
