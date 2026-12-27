package domain

import (
	"context"
	"errors"
	"time"
)

// The issue part of the forge port reads, comments on, closes and reopens
// issues on a repository's upstream forge. Adapters use the repository's
// upstream token, which never leaves the daemon.

var (
	// ErrForgeIssueNotFound means the forge has no such issue, or hides it
	// from the token. The number of a pull request is not an issue either.
	ErrForgeIssueNotFound = errors.New("issue not found on the forge")

	// ErrInvalidForgeIssueRequest is returned for malformed issue requests,
	// and for requests the forge rejects as invalid.
	ErrInvalidForgeIssueRequest = errors.New("invalid issue request")
)

// Issue states and list filters.
const (
	ForgeIssueStateOpen   = "open"
	ForgeIssueStateClosed = "closed"
	ForgeIssueStateAll    = "all"
)

// Reasons to close an issue.
const (
	ForgeIssueCompleted  = "completed"
	ForgeIssueNotPlanned = "not_planned"
)

// ForgeIssue is an issue on the upstream forge.
type ForgeIssue struct {
	Number int
	Title  string
	Body   string
	// State is open or closed.
	State string
	// StateReason is why the issue has its state, if the forge says so:
	// completed, not_planned, reopened or another word of the forge.
	StateReason string
	Author      string
	Labels      []string
	Assignees   []string
	URL         string
	// CommentsCount counts all comments, also those not in Comments.
	CommentsCount int
	CreatedAt     time.Time
	UpdatedAt     time.Time
	// ClosedAt is nil while the issue is open.
	ClosedAt *time.Time
	// Comments are the oldest comments, oldest first. Only GetIssue sets
	// them, and it may leave out the newest of very many.
	Comments []ForgeIssueComment
}

// ForgeIssueComment is a comment on an issue.
type ForgeIssueComment struct {
	ID        int64
	Author    string
	Body      string
	URL       string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ForgeIssueListOptions selects a page of ListIssues.
type ForgeIssueListOptions struct {
	// State is open (default), closed or all.
	State string
	// Limit is the most issues to return; it must be positive.
	Limit int
	// Cursor is the NextCursor of the page before, or empty.
	Cursor string
}

// ForgeIssuePage is a page of issues. It may hold fewer issues than asked for,
// even none, when more follow.
type ForgeIssuePage struct {
	Issues []ForgeIssue
	// NextCursor is empty on the last page.
	NextCursor string
}

// ForgeIssueCloseRequest closes an issue, first posting Comment if set.
type ForgeIssueCloseRequest struct {
	Comment string
	// Reason is completed, not_planned or, for the forge's default, empty.
	Reason string
}

// ForgeIssueReopenRequest reopens an issue, first posting Comment if set.
type ForgeIssueReopenRequest struct {
	Comment string
}

// ForgeIssues is the issue part of the forge port. Pull requests are never
// issues here, also on forges that number them together. Adapters that cannot
// do it return an error matching ErrUnsupported. Permission problems match
// ErrForgeAccessDenied, unknown issues ErrForgeIssueNotFound.
type ForgeIssues interface {
	// ListIssues returns a page of issues without their comments, newest
	// first. It returns ErrForgeRepoNotFound for an unknown repository and
	// ErrInvalidForgeIssueRequest for a cursor it did not give out.
	ListIssues(ctx context.Context, repo ForgeRepoRef, opts ForgeIssueListOptions) (*ForgeIssuePage, error)
	// GetIssue returns an issue with its comments.
	GetIssue(ctx context.Context, repo ForgeRepoRef, number int) (*ForgeIssue, error)
	// CommentIssue posts a comment.
	CommentIssue(ctx context.Context, repo ForgeRepoRef, number int, body string) (*ForgeIssueComment, error)
	// CloseIssue closes an issue. A closed issue stays as it is, except
	// that a different reason replaces its reason.
	CloseIssue(ctx context.Context, repo ForgeRepoRef, number int, req ForgeIssueCloseRequest) (*ForgeIssue, error)
	// ReopenIssue reopens an issue. An open issue stays as it is.
	ReopenIssue(ctx context.Context, repo ForgeRepoRef, number int, req ForgeIssueReopenRequest) (*ForgeIssue, error)
}
