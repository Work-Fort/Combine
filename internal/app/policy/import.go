package policy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ImportRequest is a policy that somebody imports on the server host, where
// nobody is signed in.
type ImportRequest struct {
	Data []byte
	// Bootstrap has only the administrators that the settings name.
	Bootstrap Bootstrap
	// Active returns the policy in force.
	Active func() (Snapshot, error)
	// Actor is the recorded author.
	Actor, Note string
}

// Import checks a policy and saves it as the next revision. It returns warnings
// about the saved policy.
func Import(ctx context.Context, store domain.Store, req ImportRequest) (*domain.PolicyRevision, []string, error) {
	pol, err := Parse(req.Data)
	if err != nil {
		return nil, nil, err
	}
	granted, err := pol.HasAdminGrant(ctx, store)
	if err != nil {
		return nil, nil, err
	}
	bootSuper, err := AnySuperAdmin(ctx, store, req.Bootstrap.SuperAdmins)
	if err != nil {
		return nil, nil, err
	}
	if len(req.Bootstrap.Admins) == 0 && !bootSuper && !granted {
		return nil, nil, fmt.Errorf("refusing a policy that grants policy:admin to nobody without a bootstrap admin")
	}
	active, err := req.Active()
	if err != nil {
		return nil, nil, err
	}
	old := active.Policy
	if old == nil {
		old = &Policy{}
	}
	// Nobody is signed in here, so the caller cannot be a super admin.
	if err := CheckSuperAdmins(ctx, store, old, pol, Caller{}); err != nil {
		auditErr := store.CreateSuperAdminAudit(ctx, &domain.SuperAdminAudit{
			ID: uuid.NewString(), ActorID: req.Actor, ActorName: req.Actor, AuthMethod: "offline",
			Action: "combine admin policy import", Result: domain.SuperAdminAuditRefused, Detail: err.Error(),
			PolicyRevision: active.Revision, CreatedAt: time.Now(),
		})
		return nil, nil, errors.Join(fmt.Errorf("%w; keep it unchanged here and edit it online as a super admin (see --bootstrap-super-admin)", err), auditErr)
	}
	if err := CheckWildcards(old, pol); err != nil {
		return nil, nil, err
	}
	if err := CheckTeams(active.Teams, old, pol); err != nil {
		return nil, nil, err
	}
	if err := CheckBundles(active.Bundles, old, pol); err != nil {
		return nil, nil, err
	}
	if err := active.Attach(pol).CheckAssertions(); err != nil {
		return nil, nil, err
	}
	super, _, err := pol.WithBootstrap(req.Bootstrap).SuperAdminWarnings(ctx, store)
	if err != nil {
		return nil, nil, err
	}
	rev, err := Save(ctx, store, pol, active.Revision, req.Actor, req.Note)
	if err != nil {
		return nil, nil, err
	}
	return rev, append(active.Attach(pol).Warnings(), super...), nil
}
