package policy

import (
	"context"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// StartRights implements domain.StartRights with the policy that Policy returns.
type StartRights struct {
	Policy func(context.Context) (*Policy, error)
}

var _ domain.StartRights = StartRights{}

// MayStartRepo implements domain.StartRights.
func (s StartRights) MayStartRepo(ctx context.Context, caller domain.Caller, name, projectID string) bool {
	pol, err := s.Policy(ctx)
	if err != nil {
		log.FromContext(ctx).Error("cannot load the policy for a first push", "err", err)
		return false
	}
	return pol != nil && !pol.HasAgent(caller.Principal.ID) && ScopeAllows(caller.Scopes, "repo:write") &&
		pol.MayCreateFor(CallerOf(caller), name, projectID)
}
