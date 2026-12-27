package webhook

import (
	"context"

	"github.com/Work-Fort/Combine/internal/domain"
)

// CollaboratorEvent is a collaborator event.
type CollaboratorEvent struct {
	Common

	// Action is the collaborator event action.
	Action CollaboratorEventAction `json:"action" url:"action"`
	// AccessLevel is the collaborator access level.
	AccessLevel domain.AccessLevel `json:"access_level" url:"access_level"`
	// Collaborator is the collaborator.
	Collaborator User `json:"collaborator" url:"collaborator"`
}

// CollaboratorEventAction is a collaborator event action.
type CollaboratorEventAction string

const (
	// CollaboratorEventAdded is a collaborator added event.
	CollaboratorEventAdded CollaboratorEventAction = "added"
	// CollaboratorEventRemoved is a collaborator removed event.
	CollaboratorEventRemoved CollaboratorEventAction = "removed"
)

// newCollaboratorEvent sends a collaborator event.
func (h Webhooks) newCollaboratorEvent(ctx context.Context, identity *domain.Identity, repo *domain.Repo, collabIdentityID string, action CollaboratorEventAction) (CollaboratorEvent, error) {
	event := domain.WebhookEventCollaborator

	payload := CollaboratorEvent{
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

	// Find repo owner.
	if repo.IdentityID != nil {
		owner, err := h.Store.GetIdentityByID(ctx, *repo.IdentityID)
		if err != nil {
			return CollaboratorEvent{}, err
		}
		payload.Repository.Owner.Username = owner.Username
	}

	payload.Repository.DefaultBranch, _ = h.getDefaultBranch(repo)

	collab, err := h.Store.GetCollabByIdentityAndRepo(ctx, collabIdentityID, repo.Name)
	if err != nil {
		return CollaboratorEvent{}, err
	}

	collabIdentity, err := h.Store.GetIdentityByID(ctx, collabIdentityID)
	if err != nil {
		return CollaboratorEvent{}, err
	}

	payload.AccessLevel = collab.AccessLevel
	payload.Collaborator.Username = collabIdentity.Username

	return payload, nil
}
