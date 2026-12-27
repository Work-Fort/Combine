package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The pull request part of the forge port reads, updates, reviews, merges and
// closes pull requests on a repository's upstream forge. Adapters use the
// repository's upstream token, which never leaves the daemon.

var (
	// ErrForgePRHeadMismatch means the pull request's head commit is not the
	// one the caller pinned. *ForgePRHeadMismatchError matches it.
	ErrForgePRHeadMismatch = errors.New("pull request head does not match head_sha")

	// ErrForgePRAlreadyMerged means the pull request is merged already.
	// *ForgePRAlreadyMergedError matches it.
	ErrForgePRAlreadyMerged = errors.New("pull request is already merged")

	// ErrForgePRNotMergeable means the forge refuses to merge the pull
	// request: it is a draft, closed, conflicting, has failing checks or is
	// held back by branch protection.
	ErrForgePRNotMergeable = errors.New("pull request is not mergeable")

	// ErrForgePRMergeMethodNotAllowed means the repository does not allow the
	// requested merge method.
	ErrForgePRMergeMethodNotAllowed = errors.New("merge method is not allowed on this repository")

	// ErrInvalidForgePRRequest is returned for malformed pull request
	// requests, and for requests the forge rejects as invalid.
	ErrInvalidForgePRRequest = errors.New("invalid pull request request")
)

// ForgePRHeadMismatchError says which head commit a pull request has instead
// of the expected one. It matches ErrForgePRHeadMismatch.
type ForgePRHeadMismatchError struct {
	Expected string
	Actual   string
}

func (e *ForgePRHeadMismatchError) Error() string {
	if e.Actual == "" {
		return fmt.Sprintf("%s: expected %s", ErrForgePRHeadMismatch, e.Expected)
	}
	return fmt.Sprintf("%s: expected %s, head is %s", ErrForgePRHeadMismatch, e.Expected, e.Actual)
}

// Is makes errors.Is(err, ErrForgePRHeadMismatch) true.
func (e *ForgePRHeadMismatchError) Is(target error) bool { return target == ErrForgePRHeadMismatch }

// ForgePRAlreadyMergedError carries the merge commit of an already merged
// pull request. It matches ErrForgePRAlreadyMerged.
type ForgePRAlreadyMergedError struct {
	MergeSHA string
}

func (e *ForgePRAlreadyMergedError) Error() string {
	if e.MergeSHA == "" {
		return ErrForgePRAlreadyMerged.Error()
	}
	return fmt.Sprintf("%s as %s", ErrForgePRAlreadyMerged, e.MergeSHA)
}

// Is makes errors.Is(err, ErrForgePRAlreadyMerged) true.
func (e *ForgePRAlreadyMergedError) Is(target error) bool { return target == ErrForgePRAlreadyMerged }

// Pull request states and list filters.
const (
	ForgePRStateOpen   = "open"
	ForgePRStateClosed = "closed"
	ForgePRStateAll    = "all"
)

// Pull request review events.
const (
	ForgePRReviewApprove        = "APPROVE"
	ForgePRReviewComment        = "COMMENT"
	ForgePRReviewRequestChanges = "REQUEST_CHANGES"
)

// ForgePR is a pull request on the upstream forge. Its JSON form is Flow's
// ForgePullRequest contract.
type ForgePR struct {
	Number            int    `json:"number"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	State             string `json:"state"`
	Merged            bool   `json:"merged"`
	Draft             bool   `json:"draft"`
	Author            string `json:"author"`
	AuthorAssociation string `json:"author_association"`
	SourceBranch      string `json:"source_branch"`
	TargetBranch      string `json:"target_branch"`
	HeadSHA           string `json:"head_sha"`
	BaseSHA           string `json:"base_sha"`
	// MergeSHA is the merge commit, set once merged.
	MergeSHA string `json:"merge_sha,omitempty"`
	URL      string `json:"url"`
	// HeadRepo is the owner/repo of the head branch, to tell forks apart.
	// It is empty when the fork is gone.
	HeadRepo       string     `json:"head_repo,omitempty"`
	Mergeable      *bool      `json:"mergeable,omitempty"`
	MergeableState string     `json:"mergeable_state,omitempty"`
	CreatedAt      time.Time  `json:"created_at,omitzero"`
	UpdatedAt      time.Time  `json:"updated_at,omitzero"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
}

// ForgePRListOptions filters ListPullRequests.
type ForgePRListOptions struct {
	// State is open (default), closed or all.
	State string
	// Head and Base, if set, are the exact branches it is between. Head is a branch
	// of HeadRepo.
	Head, Base string
	// HeadRepo is the repository of Head, as it is named now. Zero is the repository
	// itself.
	HeadRepo ForgeRepoRef
}

// ForgePRCreateRequest opens a pull request into a branch of a repository.
type ForgePRCreateRequest struct {
	Title, Body string
	// Head is the source and Base the target branch.
	Head, Base string
	// HeadRepo is the fork that Head is in, as it is named now. Zero is the repository
	// itself.
	HeadRepo ForgeRepoRef
}

// Validate returns an error matching ErrInvalidForgePRRequest if something is
// missing.
func (r ForgePRCreateRequest) Validate() error {
	if strings.TrimSpace(r.Title) == "" || r.Head == "" || r.Base == "" || r.Head == r.Base && r.HeadRepo == (ForgeRepoRef{}) {
		return fmt.Errorf("%w: a title and two different branches are required", ErrInvalidForgePRRequest)
	}
	return nil
}

// The states of a review on a forge that count as a verdict.
const (
	ForgePRReviewApproved         = "APPROVED"
	ForgePRReviewChangesRequested = "CHANGES_REQUESTED"
)

// ForgePRReview is a review that somebody submitted on a forge.
type ForgePRReview struct {
	Author string
	// State is ForgePRReviewApproved, ForgePRReviewChangesRequested or another one,
	// which is no verdict. A verdict that was dismissed is no verdict either.
	State string
	// HeadSHA is the commit that was reviewed.
	HeadSHA string
	// Trusted says that the author may write to the repository, as far as the forge
	// tells. Anybody can review a public repository.
	Trusted bool
}

// ForgePRReviewRequest submits a review.
type ForgePRReviewRequest struct {
	// Event is APPROVE, COMMENT or REQUEST_CHANGES.
	Event string
	Body  string
	// HeadSHA, if set, is the commit reviewed.
	HeadSHA string
}

// ForgePRReviewResult is a submitted review.
type ForgePRReviewResult struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	Body        string    `json:"body"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	SubmittedAt time.Time `json:"submitted_at,omitzero"`
	URL         string    `json:"url,omitempty"`
}

// ForgePRMergeRequest merges a pull request whose head is HeadSHA.
type ForgePRMergeRequest struct {
	HeadSHA       string
	MergeMethod   MergeMethod
	CommitTitle   string
	CommitMessage string
}

// ForgePRMergeResult is the outcome of a merge.
type ForgePRMergeResult struct {
	SHA     string `json:"sha"`
	Merged  bool   `json:"merged"`
	Message string `json:"message"`
}

// ForgePRCloseRequest closes a pull request, first posting Comment if set.
type ForgePRCloseRequest struct {
	Comment string
}

// ForgePRUpdate changes a pull request. Nil fields stay as they are.
type ForgePRUpdate struct {
	// Base is the new target branch.
	Base  *string
	Title *string
	// Body is the new description; empty clears it.
	Body *string
}

// Validate returns an error matching ErrInvalidForgePRRequest if u changes
// nothing, or sets an empty target branch or title.
func (u ForgePRUpdate) Validate() error {
	switch {
	case u.Base == nil && u.Title == nil && u.Body == nil:
		return fmt.Errorf("%w: base, title or body is required", ErrInvalidForgePRRequest)
	case u.Base != nil && strings.TrimSpace(*u.Base) == "":
		return fmt.Errorf("%w: base must not be empty", ErrInvalidForgePRRequest)
	case u.Title != nil && strings.TrimSpace(*u.Title) == "":
		return fmt.Errorf("%w: title must not be empty", ErrInvalidForgePRRequest)
	}
	return nil
}

// ForgePRs is the pull request part of the forge port. Adapters that cannot
// do it return an error matching ErrUnsupported. Permission problems match
// ErrForgeAccessDenied, unknown pull requests and branches ErrForgeNotFound.
type ForgePRs interface {
	// GetPullRequest returns a pull request.
	GetPullRequest(ctx context.Context, repo ForgeRepoRef, number int) (*ForgePR, error)
	// ListPullRequests returns pull requests, newest first.
	ListPullRequests(ctx context.Context, repo ForgeRepoRef, opts ForgePRListOptions) ([]ForgePR, error)
	// CreatePullRequest opens a pull request. What req.Validate or the forge refuses
	// matches ErrInvalidForgePRRequest: nothing was opened then.
	CreatePullRequest(ctx context.Context, repo ForgeRepoRef, req ForgePRCreateRequest) (*ForgePR, error)
	// BranchHead returns the commit that a branch is at.
	BranchHead(ctx context.Context, repo ForgeRepoRef, branch string) (string, error)
	// ListPullRequestReviews returns the reviews of a pull request, oldest first.
	ListPullRequestReviews(ctx context.Context, repo ForgeRepoRef, number int) ([]ForgePRReview, error)
	// UpdatePullRequest changes the target branch, title or body of a pull
	// request and returns it as changed. Updates that upd.Validate or the
	// forge refuses match ErrInvalidForgePRRequest.
	UpdatePullRequest(ctx context.Context, repo ForgeRepoRef, number int, upd ForgePRUpdate) (*ForgePR, error)
	// ReviewPullRequest submits a review.
	ReviewPullRequest(ctx context.Context, repo ForgeRepoRef, number int, req ForgePRReviewRequest) (*ForgePRReviewResult, error)
	// MergePullRequest merges a pull request if its head is req.HeadSHA. It
	// returns *ForgePRAlreadyMergedError if the pull request is merged,
	// an error matching ErrForgePRHeadMismatch if its head moved and
	// ErrForgePRNotMergeable if the forge refuses to merge it.
	MergePullRequest(ctx context.Context, repo ForgeRepoRef, number int, req ForgePRMergeRequest) (*ForgePRMergeResult, error)
	// ClosePullRequest closes a pull request without merging it.
	ClosePullRequest(ctx context.Context, repo ForgeRepoRef, number int, req ForgePRCloseRequest) (*ForgePR, error)
	// DeleteBranch deletes a branch of the repository.
	DeleteBranch(ctx context.Context, repo ForgeRepoRef, branch string) error
	// GetPullRequestDiff returns the changes of a pull request as a
	// structured diff within lim, built from the forge's per-file patches.
	// Its BaseSHA and HeadSHA are left to the caller.
	GetPullRequestDiff(ctx context.Context, repo ForgeRepoRef, number int, lim DiffLimits) (*StructuredDiff, error)
}

// ForgePRFile is a file a pull request changes, as a forge reports it.
type ForgePRFile struct {
	// Path is the new path; OldPath the path before a rename or copy.
	Path    string
	OldPath string
	// Status is a DiffStatus* value.
	Status    string
	Additions int
	Deletions int
	// SHA is the blob of the new file, if the forge reports it.
	SHA string
	// Patch holds the unified hunks; forges leave it out for binary files
	// and for patches too large to show.
	Patch string
}

// BuildForgePRDiff builds a structured diff from the files of a pull request.
// truncated says the forge capped the files.
func BuildForgePRDiff(files []ForgePRFile, truncated bool, lim DiffLimits) (*StructuredDiff, error) {
	b := NewDiffBuilder(lim)
	if truncated {
		b.MarkTruncated()
	}
	for _, f := range files {
		meta := DiffFile{
			Path: f.Path, OldPath: f.OldPath, Status: f.Status,
			Additions: f.Additions, Deletions: f.Deletions, NewSHA: f.SHA,
		}
		if meta.Status == DiffStatusDeleted {
			meta.NewSHA = ""
		}
		if f.Patch == "" {
			switch {
			case f.Additions+f.Deletions > 0:
				// The forge would not show the patch: too large.
				meta.IsTruncated = true
			case f.Status == DiffStatusModified:
				// A modification without line changes is binary.
				meta.IsBinary = true
			}
		}
		if err := b.ParsePatch(meta, f.Patch); err != nil {
			return nil, fmt.Errorf("%w: patch of %s", err, f.Path)
		}
	}
	return b.Result(), nil
}
