package webhook

import (
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// IssuePayload is the issue representation in webhook payloads.
type IssuePayload struct {
	Number     int64      `json:"number"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Status     string     `json:"status"`
	Resolution string     `json:"resolution"`
	Author     User       `json:"author"`
	Assignee   *User      `json:"assignee,omitempty"`
	Labels     []string   `json:"labels"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`
}

// CommentPayload is the comment representation in webhook payloads.
type CommentPayload struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	Author    User      `json:"author"`
	CreatedAt time.Time `json:"created_at"`
}

// IdentitySender represents an identity in webhook payloads.
type IdentitySender struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

// IssueOpenedEvent is fired when a new issue is created.
type IssueOpenedEvent struct {
	Common
	Sender IdentitySender `json:"sender"`
	Issue  IssuePayload   `json:"issue"`
}

// IssueStatusChangedEvent is fired when an issue's status changes.
type IssueStatusChangedEvent struct {
	Common
	Sender    IdentitySender `json:"sender"`
	Issue     IssuePayload   `json:"issue"`
	OldStatus string         `json:"old_status"`
	NewStatus string         `json:"new_status"`
}

// IssueClosedEvent is fired when an issue is closed.
type IssueClosedEvent struct {
	Common
	Sender     IdentitySender `json:"sender"`
	Issue      IssuePayload   `json:"issue"`
	Resolution string         `json:"resolution"`
}

// IssueCommentEvent is fired when a comment is added to an issue.
type IssueCommentEvent struct {
	Common
	Sender  IdentitySender `json:"sender"`
	Issue   IssuePayload   `json:"issue"`
	Comment CommentPayload `json:"comment"`
}

func (h Webhooks) buildIssueCommon(repo *domain.Repo, event domain.WebhookEventType) Common {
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

func buildIssuePayload(issue *domain.Issue) IssuePayload {
	p := IssuePayload{
		Number:     issue.Number,
		Title:      issue.Title,
		Body:       issue.Body,
		Status:     string(issue.Status),
		Resolution: string(issue.Resolution),
		Labels:     issue.Labels,
		CreatedAt:  issue.CreatedAt,
		UpdatedAt:  issue.UpdatedAt,
		ClosedAt:   issue.ClosedAt,
	}
	if p.Labels == nil {
		p.Labels = []string{}
	}
	return p
}

func identitySender(identity *domain.Identity) IdentitySender {
	if identity == nil {
		return IdentitySender{}
	}
	return IdentitySender{ID: identity.ID, Username: identity.Username}
}

// newIssueOpenedEvent creates a new issue opened event.
func (h Webhooks) newIssueOpenedEvent(identity *domain.Identity, repo *domain.Repo, issue *domain.Issue) IssueOpenedEvent {
	return IssueOpenedEvent{
		Common: h.buildIssueCommon(repo, domain.WebhookEventIssueOpened),
		Sender: identitySender(identity),
		Issue:  buildIssuePayload(issue),
	}
}

// newIssueStatusChangedEvent creates a new issue status changed event.
func (h Webhooks) newIssueStatusChangedEvent(identity *domain.Identity, repo *domain.Repo, issue *domain.Issue, oldStatus, newStatus string) IssueStatusChangedEvent {
	return IssueStatusChangedEvent{
		Common:    h.buildIssueCommon(repo, domain.WebhookEventIssueStatusChanged),
		Sender:    identitySender(identity),
		Issue:     buildIssuePayload(issue),
		OldStatus: oldStatus,
		NewStatus: newStatus,
	}
}

// newIssueClosedEvent creates a new issue closed event.
func (h Webhooks) newIssueClosedEvent(identity *domain.Identity, repo *domain.Repo, issue *domain.Issue, resolution string) IssueClosedEvent {
	return IssueClosedEvent{
		Common:     h.buildIssueCommon(repo, domain.WebhookEventIssueClosed),
		Sender:     identitySender(identity),
		Issue:      buildIssuePayload(issue),
		Resolution: resolution,
	}
}

// newIssueCommentEvent creates a new issue comment event.
func (h Webhooks) newIssueCommentEvent(identity *domain.Identity, repo *domain.Repo, issue *domain.Issue, comment *domain.IssueComment) IssueCommentEvent {
	return IssueCommentEvent{
		Common: h.buildIssueCommon(repo, domain.WebhookEventIssueComment),
		Sender: identitySender(identity),
		Issue:  buildIssuePayload(issue),
		Comment: CommentPayload{
			ID:        comment.ID,
			Body:      comment.Body,
			Author:    User{Username: identity.Username},
			CreatedAt: comment.CreatedAt,
		},
	}
}
