package domain

import (
	"context"
	"errors"
	"slices"
	"time"
)

// ForgeGrantAction is something that a grant allows Combine to do on a forge. It is
// also the action of the stored credential.
type ForgeGrantAction string

// The actions of a grant. Being able to do something is never one of them.
const (
	GrantSync            ForgeGrantAction = "sync"
	GrantPushBranch      ForgeGrantAction = "push_branch"
	GrantOpenPullRequest ForgeGrantAction = "open_pull_request"
	// GrantMerge never passes the merge ceiling of the repository.
	GrantMerge            ForgeGrantAction = "merge"
	GrantCreateRepository ForgeGrantAction = "create_repository"
)

// ForgeGrantEligibility says for whom Combine may use a grant.
type ForgeGrantEligibility string

// Any other value counts as GrantOwnerOnly.
const (
	GrantOwnerOnly    ForgeGrantEligibility = "owner_only"
	GrantProjectLeads ForgeGrantEligibility = "project_leads"
)

// ForgeGrantState is the state of a grant.
type ForgeGrantState string

// The states of a grant. The last two are final.
const (
	// GrantPending has no repository in Combine yet.
	GrantPending ForgeGrantState = "pending"
	GrantActive  ForgeGrantState = "active"
	// GrantRevoked was ended by its person, and GrantInvalidated by Combine.
	GrantRevoked     ForgeGrantState = "revoked"
	GrantInvalidated ForgeGrantState = "invalidated"
)

// GrantPendingTime is how long a grant waits for the repository it is for.
const GrantPendingTime = time.Hour

// ForgeGrant is lasting access to one repository on a forge that one person gave
// Combine, for named actions. The token is in the ForgeCredential with this ID.
type ForgeGrant struct {
	ID string
	// Credential is the ID of the ForgeCredential.
	Credential string
	Owner      CredentialOwner
	// AccountID and AccountLogin are the account of the token on the forge.
	AccountID, AccountLogin string
	TeamID                  string
	// ProjectID and RepoID are both set once it is bound.
	ProjectID string
	RepoID    int64

	Provider string
	// Scope is the OWNER/REPO that the credential was stored for. It stays the same
	// when the repository gets another name.
	Scope string
	// New is whether Combine creates the repository on the forge.
	New bool
	// ForgeRepoID never changes once it is set. It is empty until a new repository
	// was created.
	ForgeRepoID string
	Name        string // OWNER/REPO as it is now
	Visibility  ForgeVisibility
	// DefaultBranch is that of the upstream if there is one.
	DefaultBranch string

	// UpstreamRepoID is set for contributing through a fork: ForgeRepoID is the fork
	// then, and this the repository that it is a fork of. It never changes.
	UpstreamRepoID     string
	UpstreamName       string
	UpstreamVisibility ForgeVisibility

	// Actions can be taken away, never added.
	Actions     []ForgeGrantAction
	Eligibility ForgeGrantEligibility
	State       ForgeGrantState
	// Operation is what has reserved a pending grant, and keeps it from ending by
	// itself. Import is whether that is an import.
	Operation string
	Import    bool
	// CreateAt is when Combine asked the forge to create the repository. It asks at
	// most once until the forge has said no.
	CreateAt time.Time

	CreatedAt    time.Time
	PendingUntil time.Time
	EndedAt      time.Time
	EndedReason  string
	// Revision changes with the state, the actions and the target.
	Revision int64
	// Disposed is whether the token of an ended grant is certainly gone.
	Disposed bool
}

// Live reports whether the grant has not ended.
func (g *ForgeGrant) Live() bool { return g.State == GrantPending || g.State == GrantActive }

// Allows reports whether the grant has the action.
func (g *ForgeGrant) Allows(a ForgeGrantAction) bool { return slices.Contains(g.Actions, a) }

// Fork reports whether the grant is for contributing to an upstream through a fork.
func (g *ForgeGrant) Fork() bool { return g.UpstreamRepoID != "" }

// Target returns the ID of the repository on the forge that an action is about. With a
// fork only branches go there.
func (g *ForgeGrant) Target(a ForgeGrantAction) string {
	if g.Fork() && a != GrantPushBranch {
		return g.UpstreamRepoID
	}
	return g.ForgeRepoID
}

// Overdue reports whether a pending grant has waited too long. One that is reserved
// is never overdue.
func (g *ForgeGrant) Overdue(now time.Time) bool {
	return g.State == GrantPending && g.Operation == "" && !now.Before(g.PendingUntil)
}

// ForgeGrantStore persists grants. A row never says anything about the token.
type ForgeGrantStore interface {
	CreateForgeGrant(ctx context.Context, g *ForgeGrant) error
	// LockForgeGrant returns ErrNotFound if there is no such grant. It keeps the row
	// locked until the end of the transaction. Outside of one it only reads.
	LockForgeGrant(ctx context.Context, id string) (*ForgeGrant, error)
	// SaveForgeGrant writes everything that can change.
	SaveForgeGrant(ctx context.Context, g *ForgeGrant) error
	// ListForgeGrants returns the grants of a person, newest first, after the grant
	// with the ID after, or from the start if that is empty.
	ListForgeGrants(ctx context.Context, owner CredentialOwner, after string, limit int) ([]*ForgeGrant, error)
	// ListOpenForgeGrants returns the grants that have not ended, or whose token may
	// still be there.
	ListOpenForgeGrants(ctx context.Context) ([]*ForgeGrant, error)
	// ListRepoForgeGrants returns the live grants of a repository, oldest first.
	ListRepoForgeGrants(ctx context.Context, repoID int64) ([]*ForgeGrant, error)
}

// ErrGrantNeeded is returned when something would need the server's own access to
// a repository on a forge that Combine may only reach with a person's grant.
var ErrGrantNeeded = errors.New("this repository is only connected through the access that a person gave for it")

type forgeTokenKey struct{}

// WithForgeToken returns a context whose forge calls use a person's token, with a
// Forge made for that (ForgeEnv.Token is ForgeTokenFrom).
func WithForgeToken(ctx context.Context, token ForgeToken) context.Context {
	return context.WithValue(ctx, forgeTokenKey{}, token)
}

// ForgeTokenFrom returns the token of WithForgeToken. Without one it fails, so that
// no call goes out with other access.
func ForgeTokenFrom(ctx context.Context) (string, error) {
	t, _ := ctx.Value(forgeTokenKey{}).(ForgeToken)
	if t.Reveal() == "" {
		return "", ErrForgeTokenUnavailable
	}
	return t.Reveal(), nil
}
