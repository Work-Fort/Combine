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

var _ domain.ForgeIssues = (*Forge)(nil)

// Token permissions the issue endpoints need.
const (
	permIssuesRead  = "issues:read"
	permIssuesWrite = "issues:write"
)

const (
	// issueListMaxPages bounds the GitHub pages one ListIssues call reads.
	// GitHub lists pull requests among the issues, so a page may hold few.
	issueListMaxPages = 5
	// issueCommentsMaxPages bounds the comments GetIssue returns.
	issueCommentsMaxPages = 5
)

// issueError maps GitHub statuses of issue requests to the forge port's
// errors. notFound is the error for a missing object, which what names.
func issueError(err error, permission string, notFound error, what string) error {
	var status *StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch status.Status {
	case http.StatusNotFound:
		// GitHub also answers 404 when the token may not see the object.
		return fmt.Errorf("%w: %s (if it exists, the upstream token may lack %s)", notFound, what, permission)
	case http.StatusGone:
		// A deleted issue, or a repository with issues turned off.
		return fmt.Errorf("%w: %s: %s", notFound, what, status.Message)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: GitHub rejected the upstream token", domain.ErrForgeAccessDenied)
	case http.StatusForbidden:
		return &domain.ForgePermissionError{Permission: permission, Message: status.Message}
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: GitHub refused the request for %s: %s", domain.ErrInvalidForgeIssueRequest, what, status.Message)
	}
	return err
}

type ghIssue struct {
	Number      int     `json:"number"`
	Title       string  `json:"title"`
	Body        *string `json:"body"`
	State       string  `json:"state"`
	StateReason *string `json:"state_reason"`
	User        *ghUser `json:"user"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees     []ghUser   `json:"assignees"`
	HTMLURL       string     `json:"html_url"`
	RepositoryURL string     `json:"repository_url"`
	Comments      int        `json:"comments"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ClosedAt      *time.Time `json:"closed_at"`
	// PullRequest is only there for pull requests.
	PullRequest *struct{} `json:"pull_request"`
}

func (i *ghIssue) domain() *domain.ForgeIssue {
	out := &domain.ForgeIssue{
		Number:        i.Number,
		Title:         i.Title,
		Body:          deref(i.Body),
		State:         i.State,
		StateReason:   deref(i.StateReason),
		Author:        login(i.User),
		URL:           i.HTMLURL,
		CommentsCount: i.Comments,
		CreatedAt:     i.CreatedAt.UTC(),
		UpdatedAt:     i.UpdatedAt.UTC(),
		ClosedAt:      timePtr(i.ClosedAt),
	}
	for _, l := range i.Labels {
		out.Labels = append(out.Labels, l.Name)
	}
	for _, a := range i.Assignees {
		out.Assignees = append(out.Assignees, a.Login)
	}
	return out
}

type ghIssueComment struct {
	ID        int64     `json:"id"`
	User      *ghUser   `json:"user"`
	Body      *string   `json:"body"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (c *ghIssueComment) domain() *domain.ForgeIssueComment {
	return &domain.ForgeIssueComment{
		ID: c.ID, Author: login(c.User), Body: deref(c.Body), URL: c.HTMLURL,
		CreatedAt: c.CreatedAt.UTC(), UpdatedAt: c.UpdatedAt.UTC(),
	}
}

func issuePath(repo domain.ForgeRepoRef, number int) string {
	return repoPath(repo) + "/issues/" + strconv.Itoa(number)
}

func issueWhat(repo domain.ForgeRepoRef, number int) string {
	return fmt.Sprintf("issue #%d of %s", number, repo)
}

// issueCursor is the position of an issue in GitHub's list: its page, from 1,
// and its index there.
func issueCursor(page, index int) string {
	return strconv.Itoa(page) + "." + strconv.Itoa(index)
}

func parseIssueCursor(s string) (page, index int, err error) {
	if s == "" {
		return 1, 0, nil
	}
	p, i, _ := strings.Cut(s, ".")
	page, perr := strconv.Atoi(p)
	index, ierr := strconv.Atoi(i)
	if perr != nil || ierr != nil || page < 1 || index < 0 || index >= forgePerPage {
		return 0, 0, fmt.Errorf("%w: unknown cursor %q", domain.ErrInvalidForgeIssueRequest, s)
	}
	return page, index, nil
}

// ListIssues implements domain.ForgeIssues. It leaves out the pull requests
// GitHub lists among the issues.
func (f *Forge) ListIssues(ctx context.Context, repo domain.ForgeRepoRef, opts domain.ForgeIssueListOptions) (*domain.ForgeIssuePage, error) {
	page, index, err := parseIssueCursor(opts.Cursor)
	if err != nil {
		return nil, err
	}
	state := opts.State
	if state == "" {
		state = domain.ForgeIssueStateOpen
	}
	out := &domain.ForgeIssuePage{Issues: []domain.ForgeIssue{}}
	for range issueListMaxPages {
		var list []ghIssue
		q := url.Values{"state": {state}, "per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/issues", q, &list)
		if err != nil {
			return nil, issueError(err, permIssuesRead, domain.ErrForgeRepoNotFound, "issues of "+repo.String())
		}
		for ; index < len(list); index++ {
			if list[index].PullRequest != nil {
				continue
			}
			if len(out.Issues) == opts.Limit {
				out.NextCursor = issueCursor(page, index)
				return out, nil
			}
			out.Issues = append(out.Issues, *list[index].domain())
		}
		if !resp.HasNext {
			return out, nil
		}
		page, index = page+1, 0
	}
	out.NextCursor = issueCursor(page, 0)
	return out, nil
}

// readIssue reads an issue of repo. It refuses pull requests, which GitHub
// also serves as issues, and issues transferred to another repository, which
// it redirects to: the caller's rights are for repo only.
func (f *Forge) readIssue(ctx context.Context, repo domain.ForgeRepoRef, number int, permission string) (*ghIssue, error) {
	what := issueWhat(repo, number)
	var issue ghIssue
	if _, err := f.get(ctx, repo, issuePath(repo, number), nil, &issue); err != nil {
		return nil, issueError(err, permission, domain.ErrForgeIssueNotFound, what)
	}
	if issue.PullRequest != nil {
		return nil, fmt.Errorf("%w: #%d of %s is a pull request", domain.ErrForgeIssueNotFound, number, repo)
	}
	if issue.Number != number || !strings.HasSuffix(strings.ToLower(issue.RepositoryURL), strings.ToLower("/repos/"+repo.Owner+"/"+repo.Name)) {
		return nil, fmt.Errorf("%w: %s is in another repository now", domain.ErrForgeIssueNotFound, what)
	}
	return &issue, nil
}

// GetIssue implements domain.ForgeIssues.
func (f *Forge) GetIssue(ctx context.Context, repo domain.ForgeRepoRef, number int) (*domain.ForgeIssue, error) {
	issue, err := f.readIssue(ctx, repo, number, permIssuesRead)
	if err != nil {
		return nil, err
	}
	out := issue.domain()
	if issue.Comments == 0 {
		return out, nil
	}
	for page := 1; page <= issueCommentsMaxPages; page++ {
		var list []ghIssueComment
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}}
		resp, err := f.get(ctx, repo, issuePath(repo, number)+"/comments", q, &list)
		if err != nil {
			return nil, issueError(err, permIssuesRead, domain.ErrForgeIssueNotFound, issueWhat(repo, number))
		}
		for i := range list {
			out.Comments = append(out.Comments, *list[i].domain())
		}
		if !resp.HasNext {
			break
		}
	}
	return out, nil
}

func (f *Forge) postIssueComment(ctx context.Context, repo domain.ForgeRepoRef, number int, body string) (*domain.ForgeIssueComment, error) {
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	var comment ghIssueComment
	req := Request{Path: issuePath(repo, number) + "/comments", Token: token, Body: map[string]string{"body": body}}
	if _, err := f.client.Post(ctx, req, &comment); err != nil {
		return nil, issueError(err, permIssuesWrite, domain.ErrForgeIssueNotFound, issueWhat(repo, number))
	}
	return comment.domain(), nil
}

// CommentIssue implements domain.ForgeIssues.
func (f *Forge) CommentIssue(ctx context.Context, repo domain.ForgeRepoRef, number int, body string) (*domain.ForgeIssueComment, error) {
	if _, err := f.readIssue(ctx, repo, number, permIssuesWrite); err != nil {
		return nil, err
	}
	return f.postIssueComment(ctx, repo, number, body)
}

// CloseIssue implements domain.ForgeIssues.
func (f *Forge) CloseIssue(ctx context.Context, repo domain.ForgeRepoRef, number int, req domain.ForgeIssueCloseRequest) (*domain.ForgeIssue, error) {
	change := map[string]string{"state": domain.ForgeIssueStateClosed}
	if req.Reason != "" {
		change["state_reason"] = req.Reason
	}
	return f.changeIssue(ctx, repo, number, req.Comment, change)
}

// ReopenIssue implements domain.ForgeIssues.
func (f *Forge) ReopenIssue(ctx context.Context, repo domain.ForgeRepoRef, number int, req domain.ForgeIssueReopenRequest) (*domain.ForgeIssue, error) {
	return f.changeIssue(ctx, repo, number, req.Comment, map[string]string{"state": domain.ForgeIssueStateOpen})
}

// changeIssue posts comment, if any, and then changes the state of an issue,
// unless it has that state and reason already: GitHub would reset the reason.
func (f *Forge) changeIssue(ctx context.Context, repo domain.ForgeRepoRef, number int, comment string, change map[string]string) (*domain.ForgeIssue, error) {
	issue, err := f.readIssue(ctx, repo, number, permIssuesWrite)
	if err != nil {
		return nil, err
	}
	if comment != "" {
		if _, err := f.postIssueComment(ctx, repo, number, comment); err != nil {
			return nil, err
		}
	}
	reason := change["state_reason"]
	if issue.State == change["state"] && (reason == "" || reason == deref(issue.StateReason)) {
		if comment != "" {
			// For the new comment count and time.
			if issue, err = f.readIssue(ctx, repo, number, permIssuesRead); err != nil {
				return nil, err
			}
		}
		return issue.domain(), nil
	}
	token, err := f.token(ctx, repo)
	if err != nil {
		return nil, err
	}
	var changed ghIssue
	if _, err := f.client.Patch(ctx, Request{Path: issuePath(repo, number), Token: token, Body: change}, &changed); err != nil {
		err = issueError(err, permIssuesWrite, domain.ErrForgeIssueNotFound, issueWhat(repo, number))
		if comment != "" {
			err = fmt.Errorf("the comment was posted, but the issue was not changed: %w", err)
		}
		return nil, err
	}
	return changed.domain(), nil
}
