package web

import (
	"context"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// The answers of api_pulls.go, api_reviews.go and GET /pulls before they had
// Proto types.

type identityRef struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

type pullRequestResponse struct {
	Number       int64        `json:"number"`
	Title        string       `json:"title"`
	Body         string       `json:"body"`
	SourceBranch string       `json:"source_branch"`
	TargetBranch string       `json:"target_branch"`
	Status       string       `json:"status"`
	MergeMethod  *string      `json:"merge_method,omitempty"`
	Mergeable    *bool        `json:"mergeable,omitempty"`
	Author       identityRef  `json:"author"`
	MergedBy     *identityRef `json:"merged_by,omitempty"`
	Assignee     *identityRef `json:"assignee,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
	MergedAt     *time.Time   `json:"merged_at,omitempty"`
	ClosedAt     *time.Time   `json:"closed_at,omitempty"`
	// BaseSHA and HeadSHA are the commits the diff is between: the branch
	// tips while open, those persisted on merge or close after.
	BaseSHA      string `json:"base_sha,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	MergeBaseSHA string `json:"merge_base_sha,omitempty"`
}

// changedFileResponse is a file of GET .../pulls/{number}/files.
type changedFileResponse struct {
	Filename    string `json:"filename"`
	OldPath     string `json:"old_path,omitempty"`
	Additions   int    `json:"additions"`
	Deletions   int    `json:"deletions"`
	Status      string `json:"status"`
	IsBinary    bool   `json:"is_binary"`
	IsTruncated bool   `json:"is_truncated"`
}

type commitResponse struct {
	SHA     string    `json:"sha"`
	Message string    `json:"message"`
	Author  string    `json:"author"`
	Date    time.Time `json:"date"`
}

type repoPullRequestResponse struct {
	Repo string `json:"repo"`
	pullRequestResponse
	// ReviewState sums up the reviews: changes_requested when a reviewer's
	// latest verdict asks for changes, else approved when one approves, else
	// commented when there are only comments; empty without reviews.
	ReviewState string `json:"review_state,omitempty"`
	// CIState sums up the upstream forge checks of an open pull request's
	// head: success, failing or pending, or unknown while Combine has not
	// read them; empty without checks or upstream. It is the last known
	// state, refreshed in the background.
	CIState string `json:"ci_state,omitempty"`
}

func oldIdentity(ctx context.Context, store domain.Store, id string) identityRef {
	u := resolveIdentity(ctx, store, id)
	return identityRef{ID: u.Id, Username: u.Username}
}

func prToResponse(ctx context.Context, store domain.Store, pr *domain.PullRequest) pullRequestResponse {
	resp := pullRequestResponse{
		Number:       pr.Number,
		Title:        pr.Title,
		Body:         pr.Body,
		SourceBranch: pr.SourceBranch,
		TargetBranch: pr.TargetBranch,
		Status:       string(pr.Status),
		Author:       oldIdentity(ctx, store, pr.AuthorID),
		CreatedAt:    pr.CreatedAt,
		UpdatedAt:    pr.UpdatedAt,
		MergedAt:     pr.MergedAt,
		ClosedAt:     pr.ClosedAt,
		BaseSHA:      pr.BaseSHA,
		HeadSHA:      pr.HeadSHA,
	}
	if pr.MergeMethod != nil {
		mm := string(*pr.MergeMethod)
		resp.MergeMethod = &mm
	}
	if pr.MergedBy != nil {
		ref := oldIdentity(ctx, store, *pr.MergedBy)
		resp.MergedBy = &ref
	}
	if pr.AssigneeID != nil {
		ref := oldIdentity(ctx, store, *pr.AssigneeID)
		resp.Assignee = &ref
	}
	return resp
}

type reviewCommentResponse struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"`
	Line      int       `json:"line"`
	Side      string    `json:"side"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

type reviewResponse struct {
	ID        int64                   `json:"id"`
	Author    identityRef             `json:"author"`
	State     string                  `json:"state"`
	Body      string                  `json:"body"`
	Comments  []reviewCommentResponse `json:"comments"`
	CreatedAt time.Time               `json:"created_at"`
}

func reviewToResponse(ctx context.Context, store domain.Store, rev *domain.PullRequestReview) reviewResponse {
	out := reviewResponse{
		ID: rev.ID, Author: oldIdentity(ctx, store, rev.AuthorID), State: string(rev.State), Body: rev.Body,
		Comments: []reviewCommentResponse{}, CreatedAt: rev.CreatedAt,
	}
	for _, c := range rev.Comments {
		out.Comments = append(out.Comments, reviewCommentResponse{ID: c.ID, Path: c.Path, Line: c.Line, Side: c.Side, Body: c.Body, CreatedAt: c.CreatedAt})
	}
	return out
}

func TestPullRequestAnswersStayPlain(t *testing.T) {
	ctx, store := t.Context(), openTestStore(t)
	created := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, extra := range []string{"", "x"} {
		samePlainFor(t, func(pr *domain.PullRequest) repoPullRequestResponse {
			return repoPullRequestResponse{Repo: extra, pullRequestResponse: prToResponse(ctx, store, pr), ReviewState: extra, CIState: extra}
		}, func(pr *domain.PullRequest) *combinev1.PullRequest {
			out := pullRequestToProto(ctx, store, pr)
			out.Repo, out.ReviewState, out.CiState = extra, extra, extra
			return out
		}, &domain.PullRequest{CreatedAt: created, UpdatedAt: created})
	}
	samePlainFor(t, func(rev *domain.PullRequestReview) reviewResponse { return reviewToResponse(ctx, store, rev) },
		func(rev *domain.PullRequestReview) *combinev1.PullRequestReview {
			return reviewToProto(ctx, store, rev)
		},
		&domain.PullRequestReview{Comments: []*domain.ReviewComment{{}}})
	samePlainFor(t, func(f domain.DiffFile) changedFileResponse {
		return changedFileResponse{
			Filename: f.Path, OldPath: f.OldPath, Additions: f.Additions, Deletions: f.Deletions,
			Status: f.Status, IsBinary: f.IsBinary, IsTruncated: f.IsTruncated,
		}
	}, changedFileToProto, domain.DiffFile{})
}
