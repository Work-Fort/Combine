package webhook

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

// RepositoryEvent is a repository payload.
type RepositoryEvent struct {
	Common

	// Action is the repository event action.
	Action RepositoryEventAction `json:"action" url:"action"`
}

// RepositoryEventAction is a repository event action.
type RepositoryEventAction string

const (
	// RepositoryEventActionDelete is a repository deleted event.
	RepositoryEventActionDelete RepositoryEventAction = "delete"
	// RepositoryEventActionRename is a repository renamed event.
	RepositoryEventActionRename RepositoryEventAction = "rename"
	// RepositoryEventActionVisibilityChange is a repository visibility changed event.
	RepositoryEventActionVisibilityChange RepositoryEventAction = "visibility_change"
	// RepositoryEventActionDefaultBranchChange is a repository default branch changed event.
	RepositoryEventActionDefaultBranchChange RepositoryEventAction = "default_branch_change"
)

// newRepositoryEvent sends a repository event.
func (h Webhooks) newRepositoryEvent(ctx context.Context, identity *domain.Identity, repo *domain.Repo, action RepositoryEventAction) (RepositoryEvent, error) {
	var event domain.WebhookEventType
	switch action {
	case RepositoryEventActionVisibilityChange:
		event = domain.WebhookEventRepositoryVisibilityChange
	default:
		event = domain.WebhookEventRepository
	}

	payload := RepositoryEvent{
		Action: action,
		Common: Common{
			EventType: event,
			Repository: Repository{
				ID:          repo.ID,
				Name:        repo.Name,
				Description: repo.Description,
				ProjectName: repo.ProjectName,
				Private:     repo.Private,
				CreatedAt:   repo.CreatedAt,
				UpdatedAt:   repo.UpdatedAt,
			},
		},
	}

	if identity != nil {
		payload.Sender = User{
			Username: identity.Username,
		}
	}

	payload.Repository.HTTPURL = repoURL(h.HTTPURL, repo.Name)
	payload.Repository.SSHURL = repoURL(h.SSHURL, repo.Name)

	// Find repo owner.
	if repo.IdentityID != nil {
		owner, err := h.Store.GetIdentityByID(ctx, *repo.IdentityID)
		if err != nil {
			return RepositoryEvent{}, err
		}
		payload.Repository.Owner.Username = owner.Username
	}

	payload.Repository.DefaultBranch, _ = h.getDefaultBranch(repo)

	return payload, nil
}
