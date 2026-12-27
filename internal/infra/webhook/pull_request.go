package webhook

import (
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// PullRequestPayload is the PR representation in webhook payloads.
type PullRequestPayload struct {
	Number       int64      `json:"number"`
	Title        string     `json:"title"`
	Body         string     `json:"body"`
	SourceBranch string     `json:"source_branch"`
	TargetBranch string     `json:"target_branch"`
	Status       string     `json:"status"`
	MergeMethod  *string    `json:"merge_method,omitempty"`
	Author       User       `json:"author"`
	MergedBy     *User      `json:"merged_by,omitempty"`
	Assignee     *User      `json:"assignee,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	MergedAt     *time.Time `json:"merged_at,omitempty"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
}

// PullRequestOpenedEvent is fired when a pull request is created.
type PullRequestOpenedEvent struct {
	Common
	Sender      IdentitySender     `json:"sender"`
	PullRequest PullRequestPayload `json:"pull_request"`
}

// PullRequestClosedEvent is fired when a pull request is closed without merging.
type PullRequestClosedEvent struct {
	Common
	Sender      IdentitySender     `json:"sender"`
	PullRequest PullRequestPayload `json:"pull_request"`
}

// PullRequestMergedEvent is fired when a pull request is merged.
type PullRequestMergedEvent struct {
	Common
	Sender      IdentitySender     `json:"sender"`
	PullRequest PullRequestPayload `json:"pull_request"`
}

func (h Webhooks) buildPRCommon(repo *domain.Repo, event domain.WebhookEventType) Common {
	c := Common{
		EventType: event,
		Repository: Repository{
			ID:          repo.ID,
			Name:        repo.Name,
			Description: repo.Description,
			ProjectName: repo.ProjectName,
			Private:     repo.Private,
			HTTPURL:     repoURL(h.HTTPURL, repo.Name),
			SSHURL:      repoURL(h.SSHURL, repo.Name),
			CreatedAt:   repo.CreatedAt,
			UpdatedAt:   repo.UpdatedAt,
		},
	}
	c.Repository.DefaultBranch, _ = h.getDefaultBranch(repo)
	return c
}

func buildPRPayload(pr *domain.PullRequest) PullRequestPayload {
	p := PullRequestPayload{
		Number:       pr.Number,
		Title:        pr.Title,
		Body:         pr.Body,
		SourceBranch: pr.SourceBranch,
		TargetBranch: pr.TargetBranch,
		Status:       string(pr.Status),
		CreatedAt:    pr.CreatedAt,
		UpdatedAt:    pr.UpdatedAt,
		MergedAt:     pr.MergedAt,
		ClosedAt:     pr.ClosedAt,
	}
	if pr.MergeMethod != nil {
		mm := string(*pr.MergeMethod)
		p.MergeMethod = &mm
	}
	return p
}

// newPullRequestOpenedEvent creates a new pull request opened event.
func (h Webhooks) newPullRequestOpenedEvent(identity *domain.Identity, repo *domain.Repo, pr *domain.PullRequest) PullRequestOpenedEvent {
	return PullRequestOpenedEvent{
		Common:      h.buildPRCommon(repo, domain.WebhookEventPullRequestOpened),
		Sender:      identitySender(identity),
		PullRequest: buildPRPayload(pr),
	}
}

// newPullRequestClosedEvent creates a new pull request closed event.
func (h Webhooks) newPullRequestClosedEvent(identity *domain.Identity, repo *domain.Repo, pr *domain.PullRequest) PullRequestClosedEvent {
	return PullRequestClosedEvent{
		Common:      h.buildPRCommon(repo, domain.WebhookEventPullRequestClosed),
		Sender:      identitySender(identity),
		PullRequest: buildPRPayload(pr),
	}
}

// newPullRequestMergedEvent creates a new pull request merged event.
func (h Webhooks) newPullRequestMergedEvent(identity *domain.Identity, repo *domain.Repo, pr *domain.PullRequest) PullRequestMergedEvent {
	return PullRequestMergedEvent{
		Common:      h.buildPRCommon(repo, domain.WebhookEventPullRequestMerged),
		Sender:      identitySender(identity),
		PullRequest: buildPRPayload(pr),
	}
}

// ReviewPayload is the review representation in webhook payloads.
type ReviewPayload struct {
	ID       int64  `json:"id"`
	Author   User   `json:"author"`
	State    string `json:"state"`
	Body     string `json:"body"`
	Comments int    `json:"comments_count"`
}

// PullRequestReviewEvent is fired when a review is submitted on a pull request.
type PullRequestReviewEvent struct {
	Common
	Sender      IdentitySender     `json:"sender"`
	PullRequest PullRequestPayload `json:"pull_request"`
	Review      ReviewPayload      `json:"review"`
}

// newPullRequestReviewEvent creates a new pull request review event.
func (h Webhooks) newPullRequestReviewEvent(identity *domain.Identity, repo *domain.Repo, pr *domain.PullRequest, review *domain.PullRequestReview) PullRequestReviewEvent {
	return PullRequestReviewEvent{
		Common:      h.buildPRCommon(repo, domain.WebhookEventPullRequestReview),
		Sender:      identitySender(identity),
		PullRequest: buildPRPayload(pr),
		Review: ReviewPayload{
			ID:       review.ID,
			Author:   User{Username: identity.Username},
			State:    string(review.State),
			Body:     review.Body,
			Comments: len(review.Comments),
		},
	}
}
