package webhook

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

// BranchTagEvent is a branch or tag event.
type BranchTagEvent struct {
	Common

	// Ref is the branch or tag name.
	Ref string `json:"ref" url:"ref"`
	// Before is the previous commit SHA.
	Before string `json:"before" url:"before"`
	// After is the current commit SHA.
	After string `json:"after" url:"after"`
	// Created is whether the branch or tag was created.
	Created bool `json:"created" url:"created"`
	// Deleted is whether the branch or tag was deleted.
	Deleted bool `json:"deleted" url:"deleted"`
}

// newBranchTagEvent sends a branch or tag event.
func (h Webhooks) newBranchTagEvent(ctx context.Context, identity *domain.Identity, repo *domain.Repo, ref, before, after string) (BranchTagEvent, error) {
	var event domain.WebhookEventType
	if domain.IsZeroHash(before) {
		event = domain.WebhookEventBranchTagCreate
	} else if domain.IsZeroHash(after) {
		event = domain.WebhookEventBranchTagDelete
	} else {
		return BranchTagEvent{}, fmt.Errorf("invalid branch or tag event: before=%q after=%q", before, after)
	}

	payload := BranchTagEvent{
		Ref:     ref,
		Before:  before,
		After:   after,
		Created: domain.IsZeroHash(before),
		Deleted: domain.IsZeroHash(after),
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
			return BranchTagEvent{}, err
		}
		payload.Repository.Owner.Username = owner.Username
	}

	payload.Repository.DefaultBranch, _ = h.getDefaultBranch(repo)

	return payload, nil
}
