package github

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/forge/fake"
	"github.com/Work-Fort/Combine/internal/infra/forge/forgetest"
)

func ghPRBody(pr *domain.ForgePR) map[string]any {
	head := map[string]any{"full_name": pr.HeadRepo, "id": 1296269}
	if pr.HeadRepo != "acme/app" {
		head["id"] = 1296270
	}
	mergeSHA := "test-merge-commit"
	if pr.Merged {
		mergeSHA = pr.MergeSHA
	}
	return map[string]any{
		"number": pr.Number, "title": pr.Title, "body": pr.Body, "state": pr.State, "merged": pr.Merged, "draft": pr.Draft,
		"author_association": pr.AuthorAssociation, "html_url": pr.URL, "merge_commit_sha": mergeSHA, "mergeable": pr.Mergeable,
		"mergeable_state": pr.MergeableState, "created_at": pr.CreatedAt, "updated_at": pr.UpdatedAt, "merged_at": pr.MergedAt,
		"user": map[string]any{"login": pr.Author},
		"head": map[string]any{"ref": pr.SourceBranch, "sha": pr.HeadSHA, "repo": head},
		"base": map[string]any{"ref": pr.TargetBranch, "sha": pr.BaseSHA, "repo": map[string]any{"full_name": "acme/app", "id": 1296269}},
	}
}

// serveGitHubPRs answers as GitHub's REST API does, with the state of f.
func serveGitHubPRs(t *testing.T, f *fake.Forge) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		ctx := r.Context()
		write := func(status int, body any) bool {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet && status == http.StatusOK {
				etag := fmt.Sprintf(`"%x"`, sha256.Sum256(raw))
				w.Header().Set("ETag", etag)
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return true
				}
			}
			w.WriteHeader(status)
			_, _ = w.Write(raw)
			return true
		}
		fail := func(status int, message string) bool { return write(status, map[string]any{"message": message}) }
		answer := func(status int, body func() any, err error) bool {
			switch {
			case err == nil:
				return write(status, body())
			case errors.Is(err, domain.ErrForgeNotFound):
				return fail(404, "Not Found")
			case errors.Is(err, domain.ErrInvalidForgePRRequest):
				return fail(422, "Validation Failed")
			case errors.As(err, new(*domain.ForgePRHeadMismatchError)):
				return fail(409, "Head branch was modified. Review and try the merge again.")
			}
			return fail(405, "Pull Request is not mergeable")
		}
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/")
		if !ok {
			return fail(404, "Not Found")
		}
		var in struct {
			Title, Body, Base          *string
			Head, State, Event, Sha    string
			CommitID                   string `json:"commit_id"`
			MergeMethod                string `json:"merge_method"`
			CommitTitle, CommitMessage string
		}
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Error(err)
			}
		}
		if branch, ok := strings.CutPrefix(path, "git/ref/heads/"); ok && r.Method == http.MethodGet {
			sha, err := f.BranchHead(ctx, appRef, branch)
			return answer(200, func() any {
				return map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": sha, "type": "commit"}}
			}, err)
		}
		if branch, ok := strings.CutPrefix(path, "git/refs/heads/"); ok && r.Method == http.MethodDelete {
			if err := f.DeleteBranch(ctx, appRef, branch); err != nil {
				return fail(422, "Reference does not exist")
			}
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		parts := strings.Split(path, "/")
		if parts[0] == "pulls" && len(parts) == 1 {
			if r.Method == http.MethodPost {
				req := domain.ForgePRCreateRequest{Title: deref(in.Title), Body: deref(in.Body), Head: in.Head, Base: deref(in.Base)}
				if branch, ok := strings.CutPrefix(in.Head, "contributor:"); ok {
					req.Head, req.HeadRepo = branch, forkRef
				}
				pr, err := f.CreatePullRequest(ctx, appRef, req)
				return answer(201, func() any { return ghPRBody(pr) }, err)
			}
			q := r.URL.Query()
			head := q.Get("head")
			owner, branch, ok := strings.Cut(head, ":")
			if head != "" && !ok {
				t.Errorf("head = %q: GitHub ignores it without the owner", head)
			}
			opts := domain.ForgePRListOptions{State: q.Get("state"), Head: branch, Base: q.Get("base")}
			if owner == "contributor" {
				opts.HeadRepo = forkRef
			}
			prs, err := f.ListPullRequests(ctx, appRef, opts)
			return answer(200, func() any {
				out := []any{}
				for i := range prs {
					out = append(out, ghPRBody(&prs[i]))
				}
				return out
			}, err)
		}
		if len(parts) < 2 {
			return fail(404, "Not Found")
		}
		number, _ := strconv.Atoi(parts[1])
		switch call := r.Method + " " + parts[0] + "/" + strings.Join(parts[2:], "/"); call {
		case "GET pulls/":
			pr, err := f.GetPullRequest(ctx, appRef, number)
			return answer(200, func() any { return ghPRBody(pr) }, err)
		case "GET pulls/files":
			if number != forgetest.PROpen {
				return fail(404, "Not Found")
			}
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", `<https://`+r.Host+`/x?page=2>; rel="next"`)
			}
			return write(200, json.RawMessage(prFilesPage(t, r.URL.Query().Get("page"))))
		case "GET pulls/reviews":
			list, err := f.ListPullRequestReviews(ctx, appRef, number)
			return answer(200, func() any {
				out := []any{}
				for _, v := range list {
					association := "NONE"
					if v.Trusted {
						association = "MEMBER"
					}
					out = append(out, map[string]any{"state": v.State, "commit_id": v.HeadSHA, "author_association": association, "user": map[string]any{"login": v.Author}})
				}
				return out
			}, err)
		case "POST pulls/reviews":
			v, err := f.ReviewPullRequest(ctx, appRef, number, domain.ForgePRReviewRequest{Event: in.Event, Body: deref(in.Body), HeadSHA: in.CommitID})
			return answer(200, func() any {
				return map[string]any{"id": v.ID, "state": v.State, "body": v.Body, "commit_id": v.HeadSHA, "submitted_at": v.SubmittedAt, "html_url": v.URL}
			}, err)
		case "PUT pulls/merge":
			res, err := f.MergePullRequest(ctx, appRef, number, domain.ForgePRMergeRequest{HeadSHA: in.Sha, MergeMethod: domain.MergeMethod(in.MergeMethod)})
			return answer(200, func() any { return map[string]any{"sha": res.SHA, "merged": res.Merged, "message": res.Message} }, err)
		case "POST issues/comments":
			_, err := f.GetPullRequest(ctx, appRef, number)
			return answer(201, func() any { return map[string]any{"id": 1} }, err)
		case "PATCH pulls/":
			if in.State == "closed" {
				pr, err := f.ClosePullRequest(ctx, appRef, number, domain.ForgePRCloseRequest{})
				return answer(200, func() any { return ghPRBody(pr) }, err)
			}
			pr, err := f.UpdatePullRequest(ctx, appRef, number, domain.ForgePRUpdate{Title: in.Title, Body: in.Body, Base: in.Base})
			return answer(200, func() any { return ghPRBody(pr) }, err)
		}
		return fail(404, "Not Found")
	}
}

func TestForgePRConformance(t *testing.T) {
	missing := appRef
	missing.Name = "gone"
	newForge := func(t *testing.T) *Forge {
		f := fake.New()
		f.Put(appRef, forgetest.FixtureSettings(), forgetest.FixtureRules())
		for _, pr := range forgetest.FixturePRs(appRef) {
			f.PutPR(appRef, pr)
		}
		f.PutPRFiles(appRef, forgetest.PROpen, forgetest.FixturePRFiles())
		f.Put(forkRef, forgetest.FixtureSettings(), nil)
		f.SetBranchHead(forkRef, forgetest.ForkBranch, forgetest.PRHeadSHA)
		g := newFakeGitHub(t)
		g.override = serveGitHubPRs(t, f)
		return g.forge(t, adminToken)
	}
	forgetest.RunPRs(t, forgetest.PRHarness{
		New: func(t *testing.T) domain.ForgePRs { return newForge(t) },
		NewEvents: func(t *testing.T) (domain.ForgePRs, domain.ForgeEvents) {
			f := newForge(t)
			return f, &Events{client: f.client, tokens: f.tokens}
		},
		Repo: appRef, Missing: missing, Fork: forkRef, RepoID: "1296269", ForkID: "1296270",
	})
}
