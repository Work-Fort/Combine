package github

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

const (
	prHead  = "0123456789abcdef0123456789abcdef01234567"
	prOther = "89abcdef0123456789abcdef0123456789abcdef"
	prMerge = "fedcba9876543210fedcba9876543210fedcba98"
)

// prFake serves the pull request endpoints of acme/app, recording writes.
type prFake struct {
	g *fakeGitHub

	mu sync.Mutex
	// merged reports PR 7 as merged by someone else.
	merged bool
	// mergeStatus and mergeMsg, when set, fail the merge.
	mergeStatus int
	mergeMsg    string
	requests    []string
	bodies      []map[string]any
}

func ghPRJSON(number int, state string, merged, draft bool, head, headRepo string) string {
	mergedAt, mergeSHA := "null", `"test-merge-commit"`
	if merged {
		mergedAt, mergeSHA = `"2026-12-17T11:00:00Z"`, `"`+prMerge+`"`
	}
	repo := "null"
	if headRepo != "" {
		repo = `{"full_name":"` + headRepo + `"}`
	}
	return fmt.Sprintf(`{"number":%d,"title":"Bump x","body":null,"state":%q,"merged":%t,"draft":%t,"author_association":"NONE",
		"html_url":"https://github.com/acme/app/pull/%d","merge_commit_sha":%s,"mergeable":true,"mergeable_state":"clean",
		"created_at":"2026-12-17T10:00:00Z","updated_at":"2026-12-17T10:30:00Z","merged_at":%s,
		"user":{"login":"dependabot[bot]"},
		"head":{"ref":"dependabot/go/x","sha":%q,"repo":%s},"base":{"ref":"main","sha":"aaaa","repo":{"full_name":"acme/app"}}}`,
		number, state, merged, draft, number, mergeSHA, mergedAt, head, repo)
}

// prFilesPage serves forgetest.FixturePRFiles as GitHub does, two files a
// page.
func prFilesPage(t *testing.T, page string) string {
	t.Helper()
	status := map[string]string{
		domain.DiffStatusAdded: "added", domain.DiffStatusDeleted: "removed",
		domain.DiffStatusModified: "modified", domain.DiffStatusRenamed: "renamed",
	}
	var out []map[string]any
	for _, f := range forgetest.FixturePRFiles() {
		e := map[string]any{
			"sha": f.SHA, "filename": f.Path, "status": status[f.Status], "additions": f.Additions,
			"deletions": f.Deletions, "changes": f.Additions + f.Deletions,
		}
		if f.Patch != "" {
			e["patch"] = f.Patch
		}
		if f.OldPath != "" {
			e["previous_filename"] = f.OldPath
		}
		out = append(out, e)
	}
	if page == "1" {
		out = out[:2]
	} else {
		out = out[2:]
	}
	data, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func newPRFake(t *testing.T) *prFake {
	t.Helper()
	f := &prFake{g: newFakeGitHub(t)}
	f.g.override = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") == "Bearer ghp_wrong" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return true
		}
		if r.Header.Get("Authorization") == "Bearer ghp_none" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
			return true
		}
		if !strings.Contains(r.URL.Path, "/pulls") && !strings.Contains(r.URL.Path, "/issues/") && !strings.Contains(r.URL.Path, "/git/refs/") {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.EscapedPath())
		var body map[string]any
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			if err := json.Unmarshal(data, &body); err != nil {
				t.Error(err)
			}
		}
		f.bodies = append(f.bodies, body)
		write := func(status int, s string) bool {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(s))
			return true
		}
		state := "open"
		if f.merged {
			state = "closed"
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/7/files":
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=2>; rel="next"`, f.g.URL))
			}
			return write(200, prFilesPage(t, r.URL.Query().Get("page")))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls/7":
			return write(200, ghPRJSON(7, state, f.merged, false, prHead, "acme/app"))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/pulls":
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/x?page=2>; rel="next"`, f.g.URL))
				return write(200, "["+ghPRJSON(9, r.URL.Query().Get("state"), false, true, prOther, "")+"]")
			}
			return write(200, "["+ghPRJSON(7, "open", false, false, prHead, "acme/app")+"]")
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/pulls/7/reviews":
			if body["event"] == "APPROVE" && body["commit_id"] == prOther {
				return write(422, `{"message":"Unprocessable Entity","errors":["Can not approve your own pull request"]}`)
			}
			return write(200, `{"id":80,"state":"APPROVED","body":"","commit_id":"`+prHead+`","submitted_at":"2026-12-17T12:00:00Z","html_url":"https://github.com/acme/app/pull/7#pullrequestreview-80"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/app/pulls/7/merge":
			if f.mergeStatus != 0 {
				return write(f.mergeStatus, `{"message":"`+f.mergeMsg+`"}`)
			}
			return write(200, `{"sha":"`+prMerge+`","merged":true,"message":"Pull Request successfully merged"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/app/issues/7/comments":
			return write(201, `{"id":1}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/pulls/7" && body["state"] == nil:
			if body["base"] == "gone" {
				return write(422, `{"message":"Validation Failed","errors":[{"message":"Proposed base branch 'gone' was not found"}]}`)
			}
			return write(200, strings.Replace(ghPRJSON(7, "open", false, false, prHead, "acme/app"), `"base":{"ref":"main"`, `"base":{"ref":"release/1"`, 1))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/app/pulls/7":
			return write(200, ghPRJSON(7, "closed", false, false, prHead, "acme/app"))
		case r.Method == http.MethodDelete && r.URL.EscapedPath() == "/repos/acme/app/git/refs/heads/dependabot/go/x":
			w.WriteHeader(http.StatusNoContent)
			return true
		case r.Method == http.MethodDelete && r.URL.EscapedPath() == "/repos/acme/app/git/refs/heads/gone":
			return write(422, `{"message":"Reference does not exist"}`)
		}
		return write(404, `{"message":"Not Found"}`)
	}
	return f
}

func (f *prFake) set(edit func(*prFake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit(f)
}

func (f *prFake) last() (string, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[len(f.requests)-1], f.bodies[len(f.bodies)-1]
}

func TestForgePRDiff(t *testing.T) {
	f := newPRFake(t)
	fg := f.g.forge(t, adminToken)
	d, err := fg.GetPullRequestDiff(t.Context(), appRef, 7, domain.DefaultDiffLimits(""))
	if err != nil {
		t.Fatal(err)
	}
	forgetest.CheckPRDiff(t, d)
	one, err := fg.GetPullRequestDiff(t.Context(), appRef, 7, domain.FullFileDiffLimits("gone.txt"))
	if err != nil || len(one.Files) != 1 || one.Files[0].Path != "gone.txt" || one.TotalFiles != 1 {
		t.Errorf("diff of gone.txt = %+v, %v", one, err)
	}
	if _, err := fg.GetPullRequestDiff(t.Context(), appRef, 8, domain.DefaultDiffLimits("")); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("diff of unknown PR = %v", err)
	}
}

func TestForgePRs(t *testing.T) {
	f := newPRFake(t)
	fg := f.g.forge(t, adminToken)
	ctx := t.Context()

	pr, err := fg.GetPullRequest(ctx, appRef, 7)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || pr.State != "open" || pr.Merged || pr.Author != "dependabot[bot]" || pr.HeadSHA != prHead ||
		pr.SourceBranch != "dependabot/go/x" || pr.TargetBranch != "main" || pr.HeadRepo != "acme/app" || pr.MergeSHA != "" ||
		pr.Mergeable == nil || !*pr.Mergeable || pr.URL != "https://github.com/acme/app/pull/7" || pr.CreatedAt.IsZero() {
		t.Errorf("GetPullRequest = %+v", pr)
	}
	if _, err := fg.GetPullRequest(ctx, appRef, 8); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown PR = %v", err)
	}

	list, err := fg.ListPullRequests(ctx, appRef, domain.ForgePRListOptions{State: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Number != 9 || !list[0].Draft || list[0].HeadRepo != "" || list[0].State != "all" || list[1].Number != 7 {
		t.Errorf("ListPullRequests = %+v", list)
	}

	review, err := fg.ReviewPullRequest(ctx, appRef, 7, domain.ForgePRReviewRequest{Event: "APPROVE", HeadSHA: prHead})
	if err != nil || review.ID != 80 || review.State != "APPROVED" || review.HeadSHA != prHead || review.SubmittedAt.IsZero() {
		t.Fatalf("ReviewPullRequest = %+v, %v", review, err)
	}
	if _, body := f.last(); body["commit_id"] != prHead || body["event"] != "APPROVE" || body["body"] != nil {
		t.Errorf("review body = %v", body)
	}
	if _, err := fg.ReviewPullRequest(ctx, appRef, 7, domain.ForgePRReviewRequest{Event: "APPROVE", HeadSHA: prOther}); !errors.Is(err, domain.ErrInvalidForgePRRequest) ||
		!strings.Contains(err.Error(), "approve your own") {
		t.Errorf("refused review = %v", err)
	}

	res, err := fg.MergePullRequest(ctx, appRef, 7, domain.ForgePRMergeRequest{HeadSHA: prHead, MergeMethod: domain.MergeMethodRebase, CommitTitle: "T"})
	if err != nil || !res.Merged || res.SHA != prMerge {
		t.Fatalf("MergePullRequest = %+v, %v", res, err)
	}
	if req, body := f.last(); req != "PUT /repos/acme/app/pulls/7/merge" || body["sha"] != prHead || body["merge_method"] != "rebase" ||
		body["commit_title"] != "T" || body["commit_message"] != nil {
		t.Errorf("merge request = %s %v", req, body)
	}

	closed, err := fg.ClosePullRequest(ctx, appRef, 7, domain.ForgePRCloseRequest{Comment: "Superseded"})
	if err != nil || closed.State != "closed" {
		t.Fatalf("ClosePullRequest = %+v, %v", closed, err)
	}
	f.mu.Lock()
	n := len(f.requests)
	comment, patch := f.requests[n-2], f.requests[n-1]
	commentBody, patchBody := f.bodies[n-2], f.bodies[n-1]
	f.mu.Unlock()
	if comment != "POST /repos/acme/app/issues/7/comments" || commentBody["body"] != "Superseded" || patch != "PATCH /repos/acme/app/pulls/7" || patchBody["state"] != "closed" {
		t.Errorf("close requests = %s %v, %s %v", comment, commentBody, patch, patchBody)
	}

	if err := fg.DeleteBranch(ctx, appRef, "dependabot/go/x"); err != nil {
		t.Errorf("DeleteBranch = %v", err)
	}
	if err := fg.DeleteBranch(ctx, appRef, "gone"); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("DeleteBranch of a missing branch = %v", err)
	}
}

func TestForgePRUpdate(t *testing.T) {
	f := newPRFake(t)
	fg := f.g.forge(t, adminToken)
	ctx := t.Context()
	base, title, empty, gone := "release/1", "New title", "", "gone"

	pr, err := fg.UpdatePullRequest(ctx, appRef, 7, domain.ForgePRUpdate{Base: &base})
	if err != nil || pr.Number != 7 || pr.TargetBranch != base {
		t.Fatalf("UpdatePullRequest = %+v, %v", pr, err)
	}
	// Only the given fields are sent.
	if req, body := f.last(); req != "PATCH /repos/acme/app/pulls/7" || len(body) != 1 || body["base"] != base {
		t.Errorf("base request = %s %v", req, body)
	}
	if _, err := fg.UpdatePullRequest(ctx, appRef, 7, domain.ForgePRUpdate{Title: &title, Body: &empty}); err != nil {
		t.Fatal(err)
	}
	if _, body := f.last(); len(body) != 2 || body["title"] != title || body["body"] != "" {
		t.Errorf("title and body request = %v", body)
	}

	if _, err := fg.UpdatePullRequest(ctx, appRef, 7, domain.ForgePRUpdate{Base: &gone}); !errors.Is(err, domain.ErrInvalidForgePRRequest) || !strings.Contains(err.Error(), "was not found") {
		t.Errorf("422 = %v, want invalid", err)
	}
	if _, err := fg.UpdatePullRequest(ctx, appRef, 8, domain.ForgePRUpdate{Title: &title}); !errors.Is(err, domain.ErrForgeNotFound) {
		t.Errorf("unknown PR = %v", err)
	}
	f.mu.Lock()
	n := len(f.requests)
	f.mu.Unlock()
	for _, upd := range []domain.ForgePRUpdate{{}, {Base: &empty}, {Title: &empty}} {
		if _, err := fg.UpdatePullRequest(ctx, appRef, 7, upd); !errors.Is(err, domain.ErrInvalidForgePRRequest) {
			t.Errorf("update %+v = %v, want invalid", upd, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) != n {
		t.Errorf("invalid updates reached GitHub: %v", f.requests[n:])
	}
}

func TestForgePRMergeErrors(t *testing.T) {
	f := newPRFake(t)
	fg := f.g.forge(t, adminToken)
	ctx := t.Context()
	merge := func() error {
		_, err := fg.MergePullRequest(ctx, appRef, 7, domain.ForgePRMergeRequest{HeadSHA: prHead})
		return err
	}

	f.set(func(f *prFake) { f.mergeStatus, f.mergeMsg = 405, "Required status check test is failing." })
	if err := merge(); !errors.Is(err, domain.ErrForgePRNotMergeable) || !strings.Contains(err.Error(), "status check") {
		t.Errorf("405 = %v, want not mergeable", err)
	}
	f.set(func(f *prFake) { f.mergeStatus, f.mergeMsg = 405, "Rebase merges are not allowed on this repository." })
	if err := merge(); !errors.Is(err, domain.ErrForgePRMergeMethodNotAllowed) {
		t.Errorf("405 method = %v, want merge method not allowed", err)
	}
	f.set(func(f *prFake) {
		f.mergeStatus, f.mergeMsg = 409, "Head branch was modified. Review and try the merge again."
	})
	var mismatch *domain.ForgePRHeadMismatchError
	if err := merge(); !errors.As(err, &mismatch) || mismatch.Expected != prHead {
		t.Errorf("409 = %v, want head mismatch", err)
	}
	// A concurrent merge: GitHub refuses, and the PR reads as merged.
	f.set(func(f *prFake) { f.mergeStatus, f.mergeMsg, f.merged = 405, "Pull Request is not mergeable", true })
	var already *domain.ForgePRAlreadyMergedError
	if err := merge(); !errors.As(err, &already) || already.MergeSHA != prMerge {
		t.Errorf("concurrent merge = %v, want already merged as %s", err, prMerge)
	}
	pr, err := fg.GetPullRequest(ctx, appRef, 7)
	if err != nil || !pr.Merged || pr.MergeSHA != prMerge || pr.MergedAt == nil {
		t.Errorf("merged PR = %+v, %v", pr, err)
	}
}

func TestForgePRPermissions(t *testing.T) {
	f := newPRFake(t)
	ctx := t.Context()
	none := f.g.forge(t, "ghp_none")
	var perm *domain.ForgePermissionError
	if _, err := none.GetPullRequest(ctx, appRef, 7); !errors.As(err, &perm) || perm.Permission != "pull_requests:read" || !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("get without pull_requests:read = %v", err)
	}
	if _, err := none.MergePullRequest(ctx, appRef, 7, domain.ForgePRMergeRequest{HeadSHA: prHead}); !errors.As(err, &perm) || perm.Permission != "pull_requests:write" {
		t.Errorf("merge without pull_requests:write = %v", err)
	}
	if _, err := none.ReviewPullRequest(ctx, appRef, 7, domain.ForgePRReviewRequest{Event: "APPROVE"}); !errors.As(err, &perm) || perm.Permission != "pull_requests:write" {
		t.Errorf("review without pull_requests:write = %v", err)
	}
	if _, err := none.ClosePullRequest(ctx, appRef, 7, domain.ForgePRCloseRequest{}); !errors.As(err, &perm) || perm.Permission != "pull_requests:write" {
		t.Errorf("close without pull_requests:write = %v", err)
	}
	title := "x"
	if _, err := none.UpdatePullRequest(ctx, appRef, 7, domain.ForgePRUpdate{Title: &title}); !errors.As(err, &perm) || perm.Permission != "pull_requests:write" || !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("update without pull_requests:write = %v", err)
	}
	if err := none.DeleteBranch(ctx, appRef, "x"); !errors.As(err, &perm) || perm.Permission != "contents:write" {
		t.Errorf("delete without contents:write = %v", err)
	}
	if _, err := f.g.forge(t, "ghp_wrong").ListPullRequests(ctx, appRef, domain.ForgePRListOptions{}); !errors.Is(err, domain.ErrForgeAccessDenied) {
		t.Errorf("bad token = %v", err)
	}
}
