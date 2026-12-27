package domain

import (
	"context"
	"time"
)

// ForgeEvents is the port to what happens in the repositories of a forge. The
// upstream event poller reads it and turns what changed into events.
//
// Refusals are a *ForgeRefusedError, a paused token a *ForgeRateLimitError and
// a failing forge a *ForgeUnavailableError.
type ForgeEvents interface {
	// Open resolves the repository's token once, for all reads of one poll.
	Open(ctx context.Context, repo ForgeRepoRef) (ForgeEventReader, error)
}

// ForgeEventReader reads one repository. Listings are newest first.
type ForgeEventReader interface {
	// ListIssues lists issues by their last update. Forges that number issues
	// and pull requests together may list pull requests too.
	ListIssues(ctx context.Context, opts ForgeEventListOptions) (ForgeEventList[ForgeEventIssue], error)
	// IssueClosedBy returns who closed an issue or pull request.
	IssueClosedBy(ctx context.Context, number int64) (string, error)

	// ListPullRequests lists pull requests by their last update.
	ListPullRequests(ctx context.Context, opts ForgeEventListOptions) (ForgeEventList[ForgeEventPR], error)
	// GetPullRequest reads one pull request, as a list of one or, with a validator,
	// of none if it has not changed.
	GetPullRequest(ctx context.Context, number int64, v ForgeValidator) (ForgeEventList[ForgeEventPR], error)
	// PullRequestMerge returns who merged a pull request, and as which commit.
	// The commit is empty if the forge does not say.
	PullRequestMerge(ctx context.Context, number int64) (mergedBy, sha string, err error)
	// ListReviews lists the reviews of a pull request, oldest first, and the
	// forge's time of the answer.
	ListReviews(ctx context.Context, number int64, maxPages int) ([]ForgeEventReview, time.Time, error)

	// ListRuns lists CI runs by their creation. OpenOnly does not apply.
	ListRuns(ctx context.Context, opts ForgeEventListOptions) (ForgeEventList[ForgeEventRun], error)
	// ListCommitRuns lists the newest CI runs of a commit.
	ListCommitRuns(ctx context.Context, sha string, v ForgeValidator) (ForgeEventList[ForgeEventRun], error)
	GetRun(ctx context.Context, id int64) (*ForgeEventRun, error)

	// ListReleases lists the newest published releases.
	ListReleases(ctx context.Context, v ForgeValidator) (ForgeEventList[ForgeEventRelease], error)
	// TagCommit returns the commit a tag points to.
	TagCommit(ctx context.Context, tag string) (string, error)
	// CommitTags lists the tags on a commit. With an error, it returns those
	// found before.
	CommitTags(ctx context.Context, sha string) ([]string, error)

	// Slowdown returns how many times slower than normal to poll, given how
	// much of the token's rate limit is left.
	Slowdown() int
}

// ForgeValidator lets a forge answer that a listing has not changed, which
// costs less of the rate limit. Callers keep it and hand it back as it is.
type ForgeValidator struct {
	ETag string
	// Request identifies the request the ETag belongs to. Others ignore it.
	Request string
}

// ForgeEventListOptions choose what to list.
type ForgeEventListOptions struct {
	// OpenOnly leaves out what is closed.
	OpenOnly bool
	// Since ends the listing at older entries, if set. Some of them may still
	// be returned.
	Since time.Time
	// MaxPages is the most pages to read.
	MaxPages  int
	Validator ForgeValidator
}

// ForgeEventList is a listing, or part of one.
type ForgeEventList[T any] struct {
	Entries []T
	// Date is the forge's time of the answer.
	Date time.Time
	// NotModified means nothing changed since the validator was returned.
	// There are no entries then.
	NotModified bool
	Validator   ForgeValidator
	// FirstPage is the number of entries on the first page, and HasMore says
	// that it was not the last. NotModified vouches for the first page only.
	FirstPage int
	HasMore   bool
	// Truncated means MaxPages ended the listing.
	Truncated bool
}

// ForgeEventIssue is an issue. State is ForgePRStateOpen or ForgePRStateClosed.
type ForgeEventIssue struct {
	Number int64
	Title  string
	State  string
	// Reopened means the issue is open again after it was closed.
	Reopened          bool
	URL               string
	Author            string
	AuthorAssociation string
	ClosedBy          string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	ClosedAt          *time.Time
	// PullRequest marks a pull request in a listing of issues.
	PullRequest bool
}

// ForgeEventPR is a pull request. State is ForgePRStateOpen or
// ForgePRStateClosed. HeadRepo and BaseRepo are OWNER/NAME, and HeadRepoID and
// BaseRepoID the IDs of ForgeRepoInfo. All are empty if the forge does not say.
type ForgeEventPR struct {
	Number            int64
	Title             string
	State             string
	URL               string
	Author            string
	AuthorAssociation string
	SourceBranch      string
	HeadSHA           string
	HeadRepo          string
	HeadRepoID        string
	TargetBranch      string
	BaseRepo          string
	BaseRepoID        string
	MergeSHA          string
	// MergedBy is only set by GetPullRequest.
	MergedBy  string
	CreatedAt time.Time
	UpdatedAt time.Time
	ClosedAt  *time.Time
	MergedAt  *time.Time
}

// ForgeEventReview is a review of a pull request.
type ForgeEventReview struct {
	ID int64
	// Result is approved, changes_requested or commented, or empty for a
	// review without a verdict, such as a dismissed one.
	Result            string
	URL               string
	Author            string
	AuthorAssociation string
	CommitSHA         string
	// SubmittedAt is nil for a review that is still being written.
	SubmittedAt *time.Time
}

// ForgeEventRun is an attempt of a CI run.
type ForgeEventRun struct {
	ID      int64
	Attempt int64
	// Title names the run's workflow for people.
	Title        string
	WorkflowID   int64
	WorkflowName string
	// WorkflowFile is the path of the file that defines the workflow.
	WorkflowFile string
	// Trigger is what started the run, and ForPullRequest says that it was a
	// pull request.
	Trigger        string
	ForPullRequest bool
	// Started is false while the run waits and if it was skipped.
	Started  bool
	Finished bool
	// Conclusion is the outcome, e.g. success, failure, timed_out,
	// startup_failure, cancelled, skipped or neutral.
	Conclusion string
	URL        string
	Actor      string
	Branch     string
	SHA        string
	// HeadRepo and Repo are the OWNER/NAME of the commit's repository and of
	// the one that ran it.
	HeadRepo string
	Repo     string
	// HeadRepoID and RepoID are their IDs, as in ForgeRepoInfo.
	HeadRepoID string
	RepoID     string
	CreatedAt  time.Time
	StartedAt  time.Time
	UpdatedAt  time.Time
}

// ForgeEventRelease is a published release.
type ForgeEventRelease struct {
	ID          int64
	Tag         string
	Name        string
	URL         string
	Author      string
	PublishedAt time.Time
}
