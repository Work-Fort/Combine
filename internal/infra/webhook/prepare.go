package webhook

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Prepare implements domain.Webhooks.
func (h Webhooks) Prepare(ctx context.Context, repo *domain.Repo, by *domain.Identity, e domain.RepoEvent) (domain.WebhookMessage, error) {
	switch e := e.(type) {
	case domain.RefChanged:
		return h.newBranchTagEvent(ctx, by, repo, e.Ref, e.Before, e.After)
	case domain.RefPushed:
		return h.newPushEvent(ctx, by, repo, e.Ref, e.Before, e.After)
	case domain.CollaboratorAdded:
		return h.newCollaboratorEvent(ctx, by, repo, e.IdentityID, CollaboratorEventAdded)
	case domain.CollaboratorRemoved:
		return h.newCollaboratorEvent(ctx, by, repo, e.IdentityID, CollaboratorEventRemoved)
	case domain.RepoDeleted:
		return h.newRepositoryEvent(ctx, by, repo, RepositoryEventActionDelete)
	case domain.RepoRenamed:
		return h.newRepositoryEvent(ctx, by, repo, RepositoryEventActionRename)
	case domain.RepoVisibilityChanged:
		return h.newRepositoryEvent(ctx, by, repo, RepositoryEventActionVisibilityChange)
	case domain.IssueOpened:
		return h.newIssueOpenedEvent(by, repo, e.Issue), nil
	case domain.IssueStatusChanged:
		return h.newIssueStatusChangedEvent(by, repo, e.Issue, e.Old, e.New), nil
	case domain.IssueClosed:
		return h.newIssueClosedEvent(by, repo, e.Issue, e.Resolution), nil
	case domain.IssueCommented:
		return h.newIssueCommentEvent(by, repo, e.Issue, e.Comment), nil
	case domain.PullRequestOpened:
		return h.newPullRequestOpenedEvent(by, repo, e.PullRequest), nil
	case domain.PullRequestClosed:
		return h.newPullRequestClosedEvent(by, repo, e.PullRequest), nil
	case domain.PullRequestMerged:
		return h.newPullRequestMergedEvent(by, repo, e.PullRequest), nil
	case domain.PullRequestReviewed:
		return h.newPullRequestReviewEvent(by, repo, e.PullRequest, e.Review), nil
	}
	return nil, fmt.Errorf("%w: %T", domain.ErrInvalidWebhookEvent, e)
}
