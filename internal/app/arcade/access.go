// Package arcade holds the rules of the Arcade: who may open which game.
package arcade

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// Access decides who may open a game: the members of the Hive team that owns its
// project. A nil *Access lets nobody open anything.
type Access struct {
	policies *policy.Provider
	owner    string
}

var _ domain.GameAccess = (*Access)(nil)

// NewAccess returns an Access that reads teams and permissions from policies.
// localOwner is the OIDC subject of the owner of a local server without a Hive,
// who may then open every game, and nobody else any. Leave it empty anywhere
// else.
func NewAccess(policies *policy.Provider, localOwner string) *Access {
	return &Access{policies: policies, owner: localOwner}
}

// Player returns the player that caller acts as. That is the caller, who must
// have signed in as a person, unless onBehalfOf names the OIDC subject of
// someone else: only a service with the capability bundle:act-for-user may do
// that. Errors wrap domain.ErrNoPlayer.
func (a *Access) Player(ctx context.Context, caller auth.Identity, onBehalfOf string) (domain.Player, error) {
	person := caller.IsHuman() || caller.Principal.Kind == domain.PrincipalUser
	if onBehalfOf == "" {
		if !caller.IsHuman() || caller.Subject == "" {
			return domain.Player{}, fmt.Errorf("%w: sign in as a person", domain.ErrNoPlayer)
		}
		return domain.Player{Subject: caller.Subject}, nil
	}
	if a == nil || person ||
		!a.policies.Snapshot(ctx).Policy.Allows(policy.CallerOf(caller), policy.CapActForUser, "", "") {
		return domain.Player{}, fmt.Errorf("%w: naming a user requires a service with %s", domain.ErrNoPlayer, policy.CapActForUser)
	}
	return domain.Player{Subject: onBehalfOf}, nil
}

// MayOpen implements domain.GameAccess. Only the project counts so far.
func (a *Access) MayOpen(ctx context.Context, player domain.Player, build domain.GameBuild) bool {
	return a.Projects(ctx, player).Has(build.ProjectID)
}

// Projects returns the projects whose games player may open. Use it to filter a
// list before paging.
func (a *Access) Projects(ctx context.Context, player domain.Player) Projects {
	switch {
	case a == nil || player.Subject == "":
		return Projects{}
	case a.owner != "":
		return Projects{all: player.Subject == a.owner}
	}
	return Projects{
		teams: a.policies.Snapshot(ctx).Teams,
		who:   domain.Principal{Kind: domain.PrincipalUser, ID: player.Subject},
	}
}

// Projects is a set of projects, by Hive project ID. The zero value is empty.
// Use it for one request only.
type Projects struct {
	all   bool
	teams *policy.Teams
	who   domain.Principal
}

// Has reports whether the set contains a project. It takes constant time.
func (p Projects) Has(projectID string) bool {
	return projectID != "" && (p.all || p.teams.OwnsProject(p.who, projectID))
}

// IDs returns the sorted IDs of the projects in the set. all is set instead if
// it contains every project.
func (p Projects) IDs() (ids []string, all bool) {
	if p.all {
		return nil, true
	}
	return p.teams.ProjectsOf(p.who), false
}

// OwnsProject reports whether who, a person or an agent, is in the team that owns
// a project and so may know that it exists.
func (a *Access) OwnsProject(ctx context.Context, who domain.Principal, projectID string) bool {
	switch {
	case a == nil:
		return false
	case who.Kind == domain.PrincipalUser:
		return a.Projects(ctx, domain.Player{Subject: who.ID}).Has(projectID)
	}
	return a.policies.Snapshot(ctx).Teams.OwnsProject(who, projectID)
}

type contextKey struct{}

// WithContext returns a copy of ctx with a attached.
func WithContext(ctx context.Context, a *Access) context.Context {
	return context.WithValue(ctx, contextKey{}, a)
}

// FromContext returns the Access in ctx, or nil, which lets nobody open
// anything.
func FromContext(ctx context.Context) *Access {
	a, _ := ctx.Value(contextKey{}).(*Access)
	return a
}
