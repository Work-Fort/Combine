package domain

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

// Errors about the address of a webhook that callers may show.
var (
	// ErrWebhookURL is returned when the webhook URL is invalid.
	ErrWebhookURL = errors.New("invalid webhook URL")
	// ErrWebhookPrivateIP is returned when the webhook URL resolves to a private IP address.
	ErrWebhookPrivateIP = errors.New("webhook URL cannot resolve to private or internal IP addresses")
	// ErrWebhookInternalScheme is returned when the webhook URL names an allowed internal host without https.
	ErrWebhookInternalScheme = errors.New("webhook URL for an internal host must use https")
)

// Webhooks is the port that sends events about a repository to its webhooks.
type Webhooks interface {
	// CheckURL refuses an address that webhooks must not have, such as a private
	// one. Every delivery checks the address that it connects to again.
	CheckURL(ctx context.Context, url string) error
	// Prepare makes the message for an event that by caused in repo. It reads what
	// it needs of the repository now, which may be gone when the message is sent.
	// by may be nil.
	Prepare(ctx context.Context, repo *Repo, by *Identity, e RepoEvent) (WebhookMessage, error)
	// Send sends a message to the active webhooks that subscribe to its event, and
	// records the deliveries.
	Send(ctx context.Context, m WebhookMessage) error
	// Redeliver sends a stored delivery of w again, byte for byte, to the current
	// address of w, with a new ID and timestamp. An error means that the new
	// delivery wasn't recorded; a failed one is in the result.
	Redeliver(ctx context.Context, w Webhook, d WebhookDelivery) (Redelivery, error)
}

// WebhookMessage is an event, ready to be sent. Its adapter knows the payload.
type WebhookMessage interface {
	Event() WebhookEventType
	RepositoryID() int64
}

// RepoEvent is something that happened to a repository, one of the types below.
type RepoEvent interface{ repoEvent() }

// The events of a repository.
type (
	// RefChanged is a branch or tag that was created or deleted.
	RefChanged struct{ Ref, Before, After string }
	// RefPushed is a push to a branch or tag.
	RefPushed struct{ Ref, Before, After string }
	// CollaboratorAdded is a collaborator that a repository has now.
	CollaboratorAdded struct{ IdentityID string }
	// CollaboratorRemoved is one that is about to be removed.
	CollaboratorRemoved struct{ IdentityID string }
	// RepoDeleted is a repository that is about to be deleted.
	RepoDeleted struct{}
	// RepoRenamed is a repository with a new name.
	RepoRenamed struct{}
	// RepoVisibilityChanged is a repository that became private or public.
	RepoVisibilityChanged struct{}
	// IssueOpened is a new issue.
	IssueOpened struct{ Issue *Issue }
	// IssueStatusChanged is an issue with another status.
	IssueStatusChanged struct {
		Issue    *Issue
		Old, New string
	}
	// IssueClosed is an issue that was closed.
	IssueClosed struct {
		Issue      *Issue
		Resolution string
	}
	// IssueCommented is a comment on an issue.
	IssueCommented struct {
		Issue   *Issue
		Comment *IssueComment
	}
	// PullRequestOpened is a new pull request.
	PullRequestOpened struct{ PullRequest *PullRequest }
	// PullRequestClosed is a pull request that was closed without a merge.
	PullRequestClosed struct{ PullRequest *PullRequest }
	// PullRequestMerged is a merged pull request.
	PullRequestMerged struct{ PullRequest *PullRequest }
	// PullRequestReviewed is a review of a pull request, by the one who caused the
	// event.
	PullRequestReviewed struct {
		PullRequest *PullRequest
		Review      *PullRequestReview
	}
)

func (RefChanged) repoEvent()            {}
func (RefPushed) repoEvent()             {}
func (CollaboratorAdded) repoEvent()     {}
func (CollaboratorRemoved) repoEvent()   {}
func (RepoDeleted) repoEvent()           {}
func (RepoRenamed) repoEvent()           {}
func (RepoVisibilityChanged) repoEvent() {}
func (IssueOpened) repoEvent()           {}
func (IssueStatusChanged) repoEvent()    {}
func (IssueClosed) repoEvent()           {}
func (IssueCommented) repoEvent()        {}
func (PullRequestOpened) repoEvent()     {}
func (PullRequestClosed) repoEvent()     {}
func (PullRequestMerged) repoEvent()     {}
func (PullRequestReviewed) repoEvent()   {}

// Hook is a webhook of a repository with the events it subscribes to.
type Hook struct {
	Webhook
	ContentType WebhookContentType
	Events      []WebhookEventType
}

// Delivery is a webhook delivery with its event.
type Delivery struct {
	WebhookDelivery
	Event WebhookEventType
}

// Redelivery is the outcome of sending a stored delivery again.
type Redelivery struct {
	// ID is the ID of the new delivery.
	ID uuid.UUID
	// ResponseStatus is 0 without an answer.
	ResponseStatus int
	// RequestError says why there was no complete answer.
	RequestError error
}

// Succeeded reports whether the receiver accepted the delivery.
func (r Redelivery) Succeeded() bool {
	return r.RequestError == nil && r.ResponseStatus >= 200 && r.ResponseStatus <= 299
}
