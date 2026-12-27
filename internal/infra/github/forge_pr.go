package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgePRs = (*Forge)(nil)

// Token permissions the pull request endpoints need.
const (
	permPullRequestsWrite = "pull_requests:write"
	permContentsWrite     = "contents:write"
)

// prError maps GitHub statuses of pull request requests to the forge port's
// errors. what names the object for not-found errors.
func prError(err error, permission, what string) error {
	var status *StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch status.Status {
	case http.StatusNotFound:
		// GitHub also answers 404 when the token may not see the object.
		return fmt.Errorf("%w: %s (if it exists, the upstream token may lack %s)", domain.ErrForgeNotFound, what, permission)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: GitHub rejected the upstream token", domain.ErrForgeAccessDenied)
	case http.StatusForbidden:
		return &domain.ForgePermissionError{Permission: permission, Message: status.Message}
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: GitHub refused the request for %s: %s", domain.ErrInvalidForgePRRequest, what, status.Message)
	}
	return err
}

type ghPullRequest struct {
	Number            int        `json:"number"`
	Title             string     `json:"title"`
	Body              *string    `json:"body"`
	State             string     `json:"state"`
	Merged            bool       `json:"merged"`
	Draft             bool       `json:"draft"`
	AuthorAssociation string     `json:"author_association"`
	HTMLURL           string     `json:"html_url"`
	MergeCommitSHA    *string    `json:"merge_commit_sha"`
	Mergeable         *bool      `json:"mergeable"`
	MergeableState    string     `json:"mergeable_state"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	MergedAt          *time.Time `json:"merged_at"`
	User              *struct {
		Login string `json:"login"`
	} `json:"user"`
	Head ghPRRef `json:"head"`
	Base ghPRRef `json:"base"`
}

type ghPRRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

func (p *ghPullRequest) domain() *domain.ForgePR {
	out := &domain.ForgePR{
		Number:            p.Number,
		Title:             p.Title,
		Body:              deref(p.Body),
		State:             p.State,
		Merged:            p.Merged || p.MergedAt != nil,
		Draft:             p.Draft,
		AuthorAssociation: p.AuthorAssociation,
		SourceBranch:      p.Head.Ref,
		TargetBranch:      p.Base.Ref,
		HeadSHA:           p.Head.SHA,
		BaseSHA:           p.Base.SHA,
		URL:               p.HTMLURL,
		Mergeable:         p.Mergeable,
		MergeableState:    p.MergeableState,
		CreatedAt:         p.CreatedAt.UTC(),
		UpdatedAt:         p.UpdatedAt.UTC(),
		MergedAt:          timePtr(p.MergedAt),
	}
	if p.User != nil {
		out.Author = p.User.Login
	}
	if p.Head.Repo != nil {
		out.HeadRepo = p.Head.Repo.FullName
	}
	// For open pull requests merge_commit_sha is GitHub's test merge.
	if out.Merged {
		out.MergeSHA = deref(p.MergeCommitSHA)
	}
	return out
}

func prPath(repo domain.ForgeRepoRef, number int) string {
	return repoPath(repo) + "/pulls/" + strconv.Itoa(number)
}

func prWhat(repo domain.ForgeRepoRef, number int) string {
	return fmt.Sprintf("pull request #%d of %s", number, repo)
}

// GetPullRequest implements domain.ForgePRs.
func (f *Forge) GetPullRequest(ctx context.Context, repo domain.ForgeRepoRef, number int) (*domain.ForgePR, error) {
	var pr ghPullRequest
	if _, err := f.get(ctx, repo, prPath(repo, number), nil, &pr); err != nil {
		return nil, prError(err, permPullRequestsRead, prWhat(repo, number))
	}
	return pr.domain(), nil
}

// ListPullRequests implements domain.ForgePRs.
func (f *Forge) ListPullRequests(ctx context.Context, repo domain.ForgeRepoRef, opts domain.ForgePRListOptions) ([]domain.ForgePR, error) {
	from := opts.HeadRepo
	if from == (domain.ForgeRepoRef{}) {
		from = repo
	}
	state := opts.State
	if state == "" {
		state = domain.ForgePRStateOpen
	}
	prs := []domain.ForgePR{}
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("repository %s has more than %d %s pull requests", repo, forgePerPage*forgeMaxPages, state)
		}
		var list []ghPullRequest
		q := url.Values{"state": {state}, "per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		if opts.Head != "" {
			q.Set("head", from.Owner+":"+opts.Head)
		}
		if opts.Base != "" {
			q.Set("base", opts.Base)
		}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/pulls", q, &list)
		if err != nil {
			return nil, prError(err, permPullRequestsRead, "pull requests of "+repo.String())
		}
		for i := range list {
			pr := list[i].domain()
			if opts.Head != "" && (pr.SourceBranch != opts.Head || !strings.EqualFold(pr.HeadRepo, from.Owner+"/"+from.Name)) ||
				opts.Base != "" && pr.TargetBranch != opts.Base {
				continue
			}
			prs = append(prs, *pr)
		}
		if !resp.HasNext {
			break
		}
	}
	return prs, nil
}

// CreatePullRequest implements domain.ForgePRs.
func (f *Forge) CreatePullRequest(ctx context.Context, repo domain.ForgeRepoRef, req domain.ForgePRCreateRequest) (*domain.ForgePR, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	var pr ghPullRequest
	body := map[string]string{"title": req.Title, "body": req.Body, "head": req.Head, "base": req.Base}
	if from := req.HeadRepo; from != (domain.ForgeRepoRef{}) {
		body["head"] = from.Owner + ":" + req.Head
		if strings.EqualFold(from.Owner, repo.Owner) {
			body["head_repo"] = from.Name // GitHub can't tell the two apart by the owner
		}
	}
	if _, err := f.client.Post(ctx, Request{Path: repoPath(repo) + "/pulls", Token: token, Body: body}, &pr); err != nil {
		return nil, prError(err, permPullRequestsWrite, "a new pull request of "+repo.String())
	}
	return pr.domain(), nil
}

// BranchHead implements domain.ForgePRs. It never uses a cached answer.
func (f *Forge) BranchHead(ctx context.Context, repo domain.ForgeRepoRef, branch string) (string, error) {
	if branch == "" {
		return "", fmt.Errorf("%w: empty branch name", domain.ErrInvalidForgePRRequest)
	}
	what := fmt.Sprintf("branch %s of %s", branch, repo)
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if _, err := f.getUncached(ctx, repo, repoPath(repo)+"/git/ref/heads/"+escapeRef(branch), nil, &ref); err != nil {
		return "", prError(err, permContentsRead, what)
	}
	if ref.Ref != "refs/heads/"+branch || ref.Object.SHA == "" {
		return "", fmt.Errorf("%w: %s", domain.ErrForgeNotFound, what)
	}
	return ref.Object.SHA, nil
}

// ListPullRequestReviews implements domain.ForgePRs.
func (f *Forge) ListPullRequestReviews(ctx context.Context, repo domain.ForgeRepoRef, number int) ([]domain.ForgePRReview, error) {
	var out []domain.ForgePRReview
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("%s has too many reviews", prWhat(repo, number))
		}
		var list []struct {
			State       string `json:"state"`
			CommitID    string `json:"commit_id"`
			Association string `json:"author_association"`
			User        *struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := f.getUncached(ctx, repo, prPath(repo, number)+"/reviews", q, &list)
		if err != nil {
			return nil, prError(err, permPullRequestsRead, prWhat(repo, number))
		}
		for _, r := range list {
			if r.User == nil {
				continue // a deleted account
			}
			out = append(out, domain.ForgePRReview{
				Author: r.User.Login, State: r.State, HeadSHA: r.CommitID,
				Trusted: r.Association == "OWNER" || r.Association == "MEMBER" || r.Association == "COLLABORATOR",
			})
		}
		if !resp.HasNext {
			return out, nil
		}
	}
}

// ReviewPullRequest implements domain.ForgePRs.
func (f *Forge) ReviewPullRequest(ctx context.Context, repo domain.ForgeRepoRef, number int, req domain.ForgePRReviewRequest) (*domain.ForgePRReviewResult, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"event": req.Event}
	if req.Body != "" {
		body["body"] = req.Body
	}
	if req.HeadSHA != "" {
		body["commit_id"] = req.HeadSHA
	}
	var review struct {
		ID          int64      `json:"id"`
		State       string     `json:"state"`
		Body        *string    `json:"body"`
		CommitID    string     `json:"commit_id"`
		SubmittedAt *time.Time `json:"submitted_at"`
		HTMLURL     string     `json:"html_url"`
	}
	if _, err := f.client.Post(ctx, Request{Path: prPath(repo, number) + "/reviews", Token: token, Body: body}, &review); err != nil {
		return nil, prError(err, permPullRequestsWrite, prWhat(repo, number))
	}
	out := &domain.ForgePRReviewResult{ID: review.ID, State: review.State, Body: deref(review.Body), HeadSHA: review.CommitID, URL: review.HTMLURL}
	if review.SubmittedAt != nil {
		out.SubmittedAt = review.SubmittedAt.UTC()
	}
	return out, nil
}

// MergePullRequest implements domain.ForgePRs. GitHub answers 405 when it
// will not merge and 409 when the head moved; either may also mean a
// concurrent merge, so the pull request is read again to tell.
func (f *Forge) MergePullRequest(ctx context.Context, repo domain.ForgeRepoRef, number int, req domain.ForgePRMergeRequest) (*domain.ForgePRMergeResult, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"sha": req.HeadSHA}
	if req.MergeMethod != "" {
		body["merge_method"] = string(req.MergeMethod)
	}
	if req.CommitTitle != "" {
		body["commit_title"] = req.CommitTitle
	}
	if req.CommitMessage != "" {
		body["commit_message"] = req.CommitMessage
	}
	var res struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	_, err = f.client.Put(ctx, Request{Path: prPath(repo, number) + "/merge", Token: token, Body: body}, &res)
	if err == nil {
		return &domain.ForgePRMergeResult{SHA: res.SHA, Merged: res.Merged, Message: res.Message}, nil
	}
	var status *StatusError
	if !errors.As(err, &status) {
		return nil, err
	}
	switch status.Status {
	case http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity:
	default:
		return nil, prError(err, permPullRequestsWrite, prWhat(repo, number))
	}
	msg := strings.ToLower(status.Message)
	headMoved := status.Status == http.StatusConflict && (strings.Contains(msg, "head branch was modified") || strings.Contains(msg, "sha"))
	pr, gerr := f.GetPullRequest(ctx, repo, number)
	switch {
	case gerr == nil && pr.Merged:
		return nil, &domain.ForgePRAlreadyMergedError{MergeSHA: pr.MergeSHA}
	case gerr == nil && pr.HeadSHA != req.HeadSHA:
		return nil, &domain.ForgePRHeadMismatchError{Expected: req.HeadSHA, Actual: pr.HeadSHA}
	case headMoved:
		actual := ""
		if gerr == nil {
			actual = pr.HeadSHA
		}
		return nil, &domain.ForgePRHeadMismatchError{Expected: req.HeadSHA, Actual: actual}
	case strings.Contains(msg, "not allowed on this repository"):
		return nil, fmt.Errorf("%w: %s", domain.ErrForgePRMergeMethodNotAllowed, status.Message)
	}
	return nil, fmt.Errorf("%w: %s", domain.ErrForgePRNotMergeable, status.Message)
}

// ClosePullRequest implements domain.ForgePRs. The comment, if any, is
// posted first, so a closed pull request explains why.
func (f *Forge) ClosePullRequest(ctx context.Context, repo domain.ForgeRepoRef, number int, req domain.ForgePRCloseRequest) (*domain.ForgePR, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	what := prWhat(repo, number)
	if req.Comment != "" {
		path := repoPath(repo) + "/issues/" + strconv.Itoa(number) + "/comments"
		if _, err := f.client.Post(ctx, Request{Path: path, Token: token, Body: map[string]string{"body": req.Comment}}, nil); err != nil {
			return nil, prError(err, permPullRequestsWrite, what)
		}
	}
	var pr ghPullRequest
	if _, err := f.client.Patch(ctx, Request{Path: prPath(repo, number), Token: token, Body: map[string]string{"state": "closed"}}, &pr); err != nil {
		return nil, prError(err, permPullRequestsWrite, what)
	}
	return pr.domain(), nil
}

// UpdatePullRequest implements domain.ForgePRs.
func (f *Forge) UpdatePullRequest(ctx context.Context, repo domain.ForgeRepoRef, number int, upd domain.ForgePRUpdate) (*domain.ForgePR, error) {
	if err := upd.Validate(); err != nil {
		return nil, err
	}
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	body := map[string]string{}
	for key, value := range map[string]*string{"base": upd.Base, "title": upd.Title, "body": upd.Body} {
		if value != nil {
			body[key] = *value
		}
	}
	var pr ghPullRequest
	if _, err := f.client.Patch(ctx, Request{Path: prPath(repo, number), Token: token, Body: body}, &pr); err != nil {
		return nil, prError(err, permPullRequestsWrite, prWhat(repo, number))
	}
	return pr.domain(), nil
}

// DeleteBranch implements domain.ForgePRs.
func (f *Forge) DeleteBranch(ctx context.Context, repo domain.ForgeRepoRef, branch string) error {
	if branch == "" {
		return fmt.Errorf("%w: empty branch name", domain.ErrInvalidForgePRRequest)
	}
	token, err := f.token(ctx, repo)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("branch %s of %s", branch, repo)
	if _, err := f.client.Delete(ctx, Request{Path: repoPath(repo) + "/git/refs/heads/" + escapeRef(branch), Token: token}); err != nil {
		var status *StatusError
		// GitHub answers 422 "Reference does not exist" for deleted branches.
		if errors.As(err, &status) && status.Status == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(status.Message), "does not exist") {
			return fmt.Errorf("%w: %s", domain.ErrForgeNotFound, what)
		}
		return prError(err, permContentsWrite, what)
	}
	return nil
}

// prFilesMaxPages bounds the file pages of a pull request: GitHub lists at
// most 3000 files.
const prFilesMaxPages = 30

type ghPRFile struct {
	SHA              string `json:"sha"`
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	Patch            string `json:"patch"`
}

// domain maps a GitHub file; GitHub's statuses are added, removed,
// modified, renamed, copied, changed and unchanged.
func (p *ghPRFile) domain() domain.ForgePRFile {
	out := domain.ForgePRFile{
		Path: p.Filename, Additions: p.Additions, Deletions: p.Deletions, SHA: p.SHA, Patch: p.Patch,
		Status: domain.DiffStatusModified,
	}
	switch p.Status {
	case "added":
		out.Status = domain.DiffStatusAdded
	case "removed":
		out.Status = domain.DiffStatusDeleted
	case "renamed":
		out.Status, out.OldPath = domain.DiffStatusRenamed, p.PreviousFilename
	case "copied":
		out.Status, out.OldPath = domain.DiffStatusAdded, p.PreviousFilename
	}
	return out
}

// getUncached fetches path without the ETag cache, for large bodies such as
// patches.
func (f *Forge) getUncached(ctx context.Context, repo domain.ForgeRepoRef, path string, query url.Values, out any) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	token := ""
	if f.tokens != nil {
		var err error
		if token, err = f.tokens(ctx, repo); err != nil {
			return nil, err
		}
	}
	resp, err := f.client.Get(ctx, Request{Path: path, Query: query, Token: token}, out)
	if err != nil {
		return nil, forgeError(err)
	}
	return resp, nil
}

// GetPullRequestDiff implements domain.ForgePRs from the pull request's
// files, whose patches GitHub leaves out for binary and very large files.
func (f *Forge) GetPullRequestDiff(ctx context.Context, repo domain.ForgeRepoRef, number int, lim domain.DiffLimits) (*domain.StructuredDiff, error) {
	var files []domain.ForgePRFile
	truncated := false
	for page := 1; ; page++ {
		if page > prFilesMaxPages {
			truncated = true
			break
		}
		var list []ghPRFile
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := f.getUncached(ctx, repo, prPath(repo, number)+"/files", q, &list)
		if err != nil {
			return nil, prError(err, permPullRequestsRead, prWhat(repo, number))
		}
		for i := range list {
			files = append(files, list[i].domain())
		}
		if !resp.HasNext {
			break
		}
	}
	return domain.BuildForgePRDiff(files, truncated, lim)
}
