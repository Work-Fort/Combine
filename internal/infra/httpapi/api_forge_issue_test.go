package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Work-Fort/Combine/internal/app/backend"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/tests/testports"
)

func TestForgeIssueAPI(t *testing.T) {
	ref := domain.ForgeRepoRef{Host: "github.com", Owner: "acme", Name: "app"}
	f := fake.New()
	f.Put(ref, forgetest.FixtureSettings(), forgetest.FixtureRules())
	for _, issue := range forgetest.FixtureIssues(ref) {
		f.PutIssue(ref, issue)
	}
	f.PutPR(ref, domain.ForgePR{Number: forgetest.IssuePR, State: "open"})

	var logs bytes.Buffer
	router := newPolicyRouter(t, openTestStore(t), policy.Bootstrap{Admins: []string{"root"}},
		backend.BackendConfig{Forge: f, UpstreamAllowPrivate: true, Ports: testports.New(t.TempDir())}, log.New(&logs))
	do := func(want int, user, method, path, body, contains string, header ...string) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+user)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Errorf("%s %s %s = %d, want %d containing %q: %s", user, method, path, w.Code, want, contains, w.Body)
		}
		return w.Body.Bytes()
	}
	read := func(body []byte, m proto.Message) {
		t.Helper()
		if err := wire.Unmarshal(body, m); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
	}

	do(200, "root", "PUT", "/policy", `{"combine": [
		{"repo": "org/*", "principals": ["ops"], "capabilities": ["issue:read"]},
		{"repo": "org/*", "principals": ["bot"], "capabilities": ["issue:read", "issue:write"]},
		{"repo": "org/*", "principals": ["kazw"], "capabilities": ["repo:read", "pr:read", "pr:write"]},
	]}`, "")
	for _, name := range []string{"org/app", "org/local", "other/app"} {
		do(201, "root", "POST", "/repos", `{"name":"`+name+`"}`, "")
	}
	for _, name := range []string{"org/app", "other/app"} {
		do(200, "root", "PATCH", "/repos/"+name+"/upstream", `{"upstream_url":"https://github.com/acme/app"}`, "")
	}

	const issues = "/repos/org/app/upstream/issues"
	var list combinev1.ListUpstreamIssuesResponse
	read(do(200, "ops", "GET", issues+"?state=all&limit=3", "", `"next_cursor"`), &list)
	if list.Repo != "org/app" || list.Upstream != "github.com/acme/app" || len(list.Issues) != 3 || list.Issues[0].Number != forgetest.IssueCompleted {
		t.Errorf("list = %v", &list)
	}
	cursor := list.NextCursor
	list.Reset()
	read(do(200, "ops", "GET", issues+"?state=all&limit=3&cursor="+cursor, "", ""), &list)
	if len(list.Issues) != 1 || list.NextCursor != "" || list.Issues[0].CommentsCount != 2 || list.Issues[0].Comments != nil {
		t.Errorf("second page = %v", &list)
	}
	for _, q := range []string{"state=merged", "limit=0", "limit=x", "limit=101", "cursor=bogus"} {
		do(400, "ops", "GET", issues+"?"+q, "", `"code":"invalid_request"`)
	}
	var issue combinev1.UpstreamIssue
	read(do(200, "ops", "GET", issues+"/11", "", `"number":"11"`), &issue)
	// Every field but these is set in the fixture, so none is lost.
	for i := range issue.ProtoReflect().Descriptor().Fields().Len() {
		fd := issue.ProtoReflect().Descriptor().Fields().Get(i)
		unset := fd.Name() == protoreflect.Name("closed_at") || fd.Name() == protoreflect.Name("state_reason")
		if issue.ProtoReflect().Has(fd) == unset {
			t.Errorf("open issue: %s set = %t: %v", fd.Name(), !unset, &issue)
		}
	}
	do(200, "ops", "GET", issues+"/12", "", `"state_reason":"not_planned"`)
	do(404, "ops", "GET", issues+"/99", "", `"code":"not_found"`)
	do(404, "ops", "GET", issues+"/13", "", "is a pull request")
	do(404, "ops", "GET", "/repos/org/none/upstream/issues/11", "", `"code":"not_found"`)
	do(400, "ops", "GET", "/repos/org/local/upstream/issues", "", "no GitHub upstream_url")
	do(400, "ops", "GET", issues+"/0", "", `"code":"invalid_request"`)

	// Rights: issue:read and issue:write on the repository itself.
	do(403, "kazw", "GET", issues, "", `"code":"forbidden"`)
	do(403, "kazw", "GET", issues+"/11", "", `"code":"forbidden"`)
	do(403, "bot", "GET", "/repos/other/app/upstream/issues", "", `"code":"forbidden"`)
	for _, action := range []string{"comments", "close", "reopen"} {
		do(403, "ops", "POST", issues+"/11/"+action, `{"body":"x"}`, `"code":"forbidden"`)
		do(403, "bot", "POST", "/repos/other/app/upstream/issues/11/"+action, `{"body":"x"}`, `"code":"forbidden"`)
		do(400, "bot", "POST", issues+"/11/"+action, `{"body":`, "invalid JSON")
		do(404, "bot", "POST", issues+"/13/"+action, `{"body":"x"}`, "is a pull request")
	}
	if got := f.Issue(ref, 11); got.State != "open" || len(got.Comments) != 2 {
		t.Fatalf("refused writes reached the forge: %+v", got)
	}

	var comment combinev1.UpstreamIssueComment
	read(do(201, "bot", "POST", issues+"/11/comments", `{"body":"On it"}`, "", "X-WorkFort-Actor", "trailchaser"), &comment)
	if comment.Id == 0 || comment.Body != "On it" || comment.Author == "" || comment.Url == "" || comment.CreatedAt == nil || comment.UpdatedAt == nil {
		t.Errorf("comment = %v", &comment)
	}
	if text := logs.String(); !strings.Contains(text, "on_behalf_of=trailchaser") || !strings.Contains(text, "actor_name=bot") {
		t.Errorf("audit log = %s", text)
	}
	do(400, "bot", "POST", issues+"/11/comments", ``, `"code":"invalid_request"`)
	do(400, "bot", "POST", issues+"/11/close", `{"reason":"duplicate"}`, `"code":"invalid_request"`)
	do(200, "bot", "POST", issues+"/11/close", `{"reason":"not_planned","comment":"No","on_behalf_of":"flow"}`, `"state_reason":"not_planned"`)
	if got := f.Issue(ref, 11); got.State != "closed" || len(got.Comments) != 4 || !strings.Contains(logs.String(), "on_behalf_of=flow") {
		t.Errorf("closed issue = %+v", got)
	}
	do(200, "bot", "POST", issues+"/11/reopen", ``, `"state":"open"`)
	do(200, "bot", "POST", issues+"/14/close", ``, `"state":"closed"`)

	// Combine's own issues are still there.
	do(201, "bot", "POST", "/repos/org/app/issues", `{"title":"Local"}`, `"number":"1"`)
	do(200, "ops", "GET", "/repos/org/app/issues/1", "", "Local")

	f.DenyIssues(ref, false, true)
	do(200, "ops", "GET", issues, "", "")
	do(http.StatusFailedDependency, "bot", "POST", issues+"/11/close", `{}`, `"code":"forge_access_denied"`)
	f.DenyIssues(ref, true, true)
	do(http.StatusFailedDependency, "ops", "GET", issues, "", "issues:read")
}
