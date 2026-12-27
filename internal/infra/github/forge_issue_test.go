package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

// issueFake keeps the issues of acme/app and serves them as GitHub does.
type issueFake struct {
	g *fakeGitHub
	// issues are GitHub's JSON objects by number, comments those of an issue.
	issues   map[int]map[string]any
	comments map[int][]map[string]any
	writes   []string
	// pageSize caps per_page, to make pages without hundreds of issues.
	pageSize int
	// deny answers a write with a status and message.
	deny func(r *http.Request) (int, string)
}

func ghIssueObject(i domain.ForgeIssue) map[string]any {
	names := func(key string, list []string) []map[string]string {
		out := []map[string]string{}
		for _, s := range list {
			out = append(out, map[string]string{key: s})
		}
		return out
	}
	o := map[string]any{
		"number": i.Number, "title": i.Title, "body": nil, "state": i.State, "state_reason": nil, "user": map[string]string{"login": i.Author},
		"labels": names("name", i.Labels), "assignees": names("login", i.Assignees), "html_url": i.URL,
		"repository_url": "https://api.github.com/repos/Acme/app", "created_at": i.CreatedAt, "updated_at": i.UpdatedAt, "closed_at": i.ClosedAt,
	}
	if i.Body != "" {
		o["body"] = i.Body
	}
	if i.StateReason != "" {
		o["state_reason"] = i.StateReason
	}
	return o
}

func newIssueFake(t *testing.T) *issueFake {
	t.Helper()
	f := &issueFake{g: newFakeGitHub(t), issues: map[int]map[string]any{}, comments: map[int][]map[string]any{}, pageSize: 2}
	for _, i := range forgetest.FixtureIssues(appRef) {
		f.issues[i.Number] = ghIssueObject(i)
		for _, c := range i.Comments {
			f.comments[i.Number] = append(f.comments[i.Number], map[string]any{
				"id": c.ID, "user": map[string]string{"login": c.Author}, "body": c.Body, "html_url": c.URL, "created_at": c.CreatedAt, "updated_at": c.UpdatedAt,
			})
		}
	}
	pr := ghIssueObject(domain.ForgeIssue{Number: forgetest.IssuePR, State: "open"})
	pr["pull_request"] = map[string]string{"url": "https://api.github.com/repos/acme/app/pulls/13"}
	f.issues[forgetest.IssuePR] = pr
	f.g.override = func(w http.ResponseWriter, r *http.Request) bool { return f.serve(t, w, r) }
	return f
}

func (f *issueFake) serve(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	const prefix = "/repos/acme/app/issues"
	answer := func(status int, v any) bool {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Error(err)
		}
		return true
	}
	message := func(status int, s string) bool { return answer(status, map[string]string{"message": s}) }
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok {
		return message(404, "Not Found")
	}
	page := func(list []map[string]any) bool {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min((n-1)*f.pageSize, len(list))
		to := min(from+f.pageSize, len(list))
		if to < len(list) {
			w.Header().Set("Link", `<https://api.github.com/x>; rel="next"`)
		}
		return answer(200, list[from:to])
	}
	if rest == "" {
		list := []map[string]any{}
		for _, i := range f.issues {
			if s := r.URL.Query().Get("state"); s == "all" || s == i["state"] {
				list = append(list, f.withCount(i))
			}
		}
		slices.SortFunc(list, func(a, b map[string]any) int { return b["number"].(int) - a["number"].(int) })
		return page(list)
	}
	num, sub, _ := strings.Cut(rest[1:], "/")
	number, _ := strconv.Atoi(num)
	issue := f.issues[number]
	if issue == nil {
		return message(404, "Not Found")
	}
	if r.Method != http.MethodGet {
		data, _ := io.ReadAll(r.Body)
		f.writes = append(f.writes, r.Method+" "+rest+" "+string(data))
		if r.Header.Get("Authorization") == "Bearer "+restrictedToken {
			return message(403, "Resource not accessible by personal access token")
		}
		if f.deny != nil {
			if status, msg := f.deny(r); status != 0 {
				return message(status, msg)
			}
		}
		var body map[string]string
		if err := json.Unmarshal(data, &body); err != nil {
			t.Error(err)
		}
		if sub == "comments" {
			c := map[string]any{
				"id": 900 + len(f.writes), "user": map[string]string{"login": "combine-bot"}, "body": body["body"], "html_url": "https://github.com/c",
				"created_at": "2026-12-21T10:00:00Z", "updated_at": "2026-12-21T10:00:00Z",
			}
			f.comments[number] = append(f.comments[number], c)
			return answer(201, c)
		}
		issue["state"], issue["closed_at"], issue["state_reason"] = body["state"], nil, "reopened"
		if body["state"] == "closed" {
			issue["closed_at"], issue["state_reason"] = "2026-12-21T10:00:00Z", "completed"
			if body["state_reason"] != "" {
				issue["state_reason"] = body["state_reason"]
			}
		}
	}
	if sub == "comments" {
		return page(f.comments[number])
	}
	return answer(200, f.withCount(issue))
}

func (f *issueFake) withCount(issue map[string]any) map[string]any {
	issue["comments"] = len(f.comments[issue["number"].(int)])
	return issue
}

func TestForgeIssueConformance(t *testing.T) {
	forgetest.RunIssues(t, forgetest.IssueHarness{
		New:      func(t *testing.T) domain.ForgeIssues { return newIssueFake(t).g.forge(t, adminToken) },
		ReadOnly: func(t *testing.T) domain.ForgeIssues { return newIssueFake(t).g.forge(t, restrictedToken) },
		Repo:     appRef,
		Missing:  domain.ForgeRepoRef{Host: appRef.Host, Owner: "acme", Name: "missing"},
	})
}

func TestForgeIssueRequests(t *testing.T) {
	f := newIssueFake(t)
	fg := f.g.forge(t, adminToken)
	ctx := t.Context()
	if _, err := fg.CloseIssue(ctx, appRef, forgetest.IssueOpen, domain.ForgeIssueCloseRequest{Comment: "No", Reason: "not_planned"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fg.ReopenIssue(ctx, appRef, forgetest.IssueOpen, domain.ForgeIssueReopenRequest{}); err != nil {
		t.Fatal(err)
	}
	// No write: it is open already, or a pull request.
	if _, err := fg.ReopenIssue(ctx, appRef, forgetest.IssueBare, domain.ForgeIssueReopenRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fg.CommentIssue(ctx, appRef, forgetest.IssuePR, "x"); !errors.Is(err, domain.ErrForgeIssueNotFound) || !strings.Contains(err.Error(), "is a pull request") {
		t.Errorf("comment on a pull request = %v", err)
	}
	want := []string{
		`POST /11/comments {"body":"No"}`,
		`PATCH /11 {"state":"closed","state_reason":"not_planned"}`,
		`PATCH /11 {"state":"open"}`,
	}
	if !slices.Equal(f.writes, want) {
		t.Errorf("writes = %q, want %q", f.writes, want)
	}
}

// GitHub redirects a transferred issue to its new repository, for which the
// caller may have no rights.
func TestForgeIssueTransferred(t *testing.T) {
	for name, moved := range map[string]map[string]any{
		"other repository": {"repository_url": "https://api.github.com/repos/acme/secret"},
		"other number":     {"number": 3},
	} {
		f := newIssueFake(t)
		for k, v := range moved {
			f.issues[forgetest.IssueOpen][k] = v
		}
		fg := f.g.forge(t, adminToken)
		if _, err := fg.GetIssue(t.Context(), appRef, forgetest.IssueOpen); !errors.Is(err, domain.ErrForgeIssueNotFound) {
			t.Errorf("%s: get = %v", name, err)
		}
		if _, err := fg.CommentIssue(t.Context(), appRef, forgetest.IssueOpen, "x"); !errors.Is(err, domain.ErrForgeIssueNotFound) || len(f.writes) != 0 {
			t.Errorf("%s: comment = %v, writes %q", name, err, f.writes)
		}
	}
}

// One call reads a bounded number of pages, however few issues they hold.
func TestForgeIssueListManyPullRequests(t *testing.T) {
	f := newIssueFake(t)
	for n := 20; n < 20+2*issueListMaxPages; n++ {
		pr := ghIssueObject(domain.ForgeIssue{Number: n, State: "open"})
		pr["pull_request"] = map[string]string{}
		f.issues[n] = pr
	}
	fg := f.g.forge(t, adminToken)
	page, err := fg.ListIssues(t.Context(), appRef, domain.ForgeIssueListOptions{Limit: 10})
	if err != nil || len(page.Issues) != 0 || page.NextCursor == "" || f.g.requests.Load() != issueListMaxPages {
		t.Fatalf("first page = %+v, %v after %d requests", page, err, f.g.requests.Load())
	}
	page, err = fg.ListIssues(t.Context(), appRef, domain.ForgeIssueListOptions{Limit: 10, Cursor: page.NextCursor})
	if err != nil || len(page.Issues) != 2 || page.NextCursor != "" {
		t.Errorf("second page = %+v, %v", page, err)
	}
	for _, cursor := range []string{"0.0", "1", "1.100", "1.-1", "x.1", "1.2.3"} {
		if _, err := fg.ListIssues(t.Context(), appRef, domain.ForgeIssueListOptions{Limit: 1, Cursor: cursor}); !errors.Is(err, domain.ErrInvalidForgeIssueRequest) {
			t.Errorf("cursor %q = %v", cursor, err)
		}
	}
}

func TestForgeIssueManyComments(t *testing.T) {
	f := newIssueFake(t)
	for n := range 2 * issueCommentsMaxPages {
		f.comments[forgetest.IssueBare] = append(f.comments[forgetest.IssueBare], map[string]any{"id": n + 1})
	}
	f.comments[forgetest.IssueBare] = append(f.comments[forgetest.IssueBare], map[string]any{"id": 99})
	issue, err := f.g.forge(t, adminToken).GetIssue(t.Context(), appRef, forgetest.IssueBare)
	if err != nil || issue.CommentsCount != 2*issueCommentsMaxPages+1 || len(issue.Comments) != 2*issueCommentsMaxPages || issue.Comments[0].ID != 1 {
		t.Errorf("issue = %+v, %v", issue, err)
	}
}

func TestForgeIssueErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		msg    string
		want   error
	}{
		{403, "Unable to create comment because issue is locked.", domain.ErrForgeAccessDenied},
		{401, "Bad credentials", domain.ErrForgeAccessDenied},
		{404, "Not Found", domain.ErrForgeIssueNotFound},
		{410, "Issues are disabled for this repo", domain.ErrForgeIssueNotFound},
		{422, "Validation Failed", domain.ErrInvalidForgeIssueRequest},
	} {
		f := newIssueFake(t)
		f.deny = func(*http.Request) (int, string) { return tc.status, tc.msg }
		_, err := f.g.forge(t, adminToken).CommentIssue(t.Context(), appRef, forgetest.IssueOpen, "x")
		if !errors.Is(err, tc.want) || tc.status != 401 && tc.status != 404 && !strings.Contains(err.Error(), tc.msg) {
			t.Errorf("%d = %v, want %v", tc.status, err, tc.want)
		}
	}

	// A close that fails after its comment says so.
	f := newIssueFake(t)
	f.deny = func(r *http.Request) (int, string) {
		if r.Method == http.MethodPatch {
			return 502, "Bad gateway"
		}
		return 0, ""
	}
	_, err := f.g.forge(t, adminToken).CloseIssue(t.Context(), appRef, forgetest.IssueOpen, domain.ForgeIssueCloseRequest{Comment: "x"})
	var unavailable *domain.ForgeUnavailableError
	if !errors.As(err, &unavailable) || !strings.Contains(fmt.Sprint(err), "comment was posted") {
		t.Errorf("failed close = %v", err)
	}
}
