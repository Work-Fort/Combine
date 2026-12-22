// Package arcade holds the rules of the Arcade: who may open which game.
package arcade

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/policy"
)

// Channels says which channels their team opened to every signed-in user.
type Channels interface {
	GetWebBundleVisibility(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundleVisibility, error)
	IsWebBundleOpen(ctx context.Context, projectID, appID, digest string) (bool, error)
}

// Access decides who may open an app: the members of the Hive team that owns its
// project, and every signed-in user for the builds that are or were promoted on
// a channel that the team opened. A nil *Access lets nobody open anything.
type Access struct {
	policies *policy.Provider
	channels Channels
	owner    string
}

var _ domain.GameAccess = (*Access)(nil)

// NewAccess returns an Access that reads teams and permissions from policies,
// and what teams opened from channels, anew for every question.
// localOwner is the OIDC subject of the owner of a local server without a Hive,
// who then counts as a member of the team of every project, and nobody else of
// any. Leave it empty anywhere else.
func NewAccess(policies *policy.Provider, channels Channels, localOwner string) *Access {
	return &Access{policies: policies, channels: channels, owner: localOwner}
}

// Player returns the player that caller acts as. That is the caller, who must
// have signed in as a person, unless onBehalfOf names the OIDC subject of
// someone else: only a service with the capability bundle:act-for-user may do
// that. Errors wrap domain.ErrNoPlayer.
func (a *Access) Player(ctx context.Context, caller auth.Identity, onBehalfOf string) (domain.Player, error) {
	if onBehalfOf == "" {
		if !caller.IsHuman() || caller.Subject == "" {
			return domain.Player{}, fmt.Errorf("%w: sign in as a person", domain.ErrNoPlayer)
		}
		return domain.Player{Subject: caller.Subject}, nil
	}
	if !a.ActsForUsers(ctx, caller) {
		return domain.Player{}, fmt.Errorf("%w: naming a user requires a service with %s", domain.ErrNoPlayer, policy.CapActForUser)
	}
	return domain.Player{Subject: onBehalfOf}, nil
}

// ActsForUsers reports whether caller is a service with the capability
// bundle:act-for-user, which may name the user it acts for.
func (a *Access) ActsForUsers(ctx context.Context, caller auth.Identity) bool {
	person := caller.IsHuman() || caller.Principal.Kind == domain.PrincipalUser
	return a != nil && !person &&
		a.policies.Snapshot(ctx).Policy.Allows(policy.CallerOf(caller), policy.CapActForUser, "", "")
}

// MayOpen implements domain.GameAccess. A build that was never promoted is only
// for the team.
func (a *Access) MayOpen(ctx context.Context, user domain.Player, build domain.GameBuild) (bool, error) {
	return a.allows(ctx, user, build.ProjectID, func() (bool, error) {
		return a.channels.IsWebBundleOpen(ctx, build.ProjectID, build.GameID, build.Digest)
	})
}

// MaySee reports whether user may see a channel and what is live on it. Like
// MayOpen, it is false with every error.
func (a *Access) MaySee(ctx context.Context, user domain.Player, c domain.WebBundleChannel) (bool, error) {
	return a.allows(ctx, user, c.ProjectID, func() (bool, error) {
		v, err := a.channels.GetWebBundleVisibility(ctx, c)
		if errors.Is(err, domain.ErrNotFound) {
			return false, nil
		}
		return err == nil && v.Visibility == domain.VisibilitySignedIn, err
	})
}

// allows is the rule behind MayOpen and MaySee: opened tells whether the team
// opened the thing in question to every signed-in user.
func (a *Access) allows(ctx context.Context, user domain.Player, projectID string, opened func() (bool, error)) (bool, error) {
	v := a.Viewer(ctx, user)
	switch {
	case v.own.Has(projectID):
		return true, nil
	case !v.mayBeOpened(projectID) || a.channels == nil:
		return false, nil
	}
	return opened()
}

// Viewer returns what user may see, to filter a list by the rule of MaySee
// without a query for each entry. Use it for one request only.
func (a *Access) Viewer(ctx context.Context, user domain.Player) Viewer {
	if a == nil || user.Subject == "" {
		return Viewer{}
	}
	v := Viewer{own: a.Projects(ctx, user), signedIn: true, local: a.owner != ""}
	if !v.local {
		v.teams = a.policies.Snapshot(ctx).Teams
	}
	return v
}

// Viewer is a user who looks at a list. The zero value sees nothing.
type Viewer struct {
	own             Projects
	teams           *policy.Teams
	signedIn, local bool
}

// MaySee is Access.MaySee for a channel of a project whose visibility is known.
func (v Viewer) MaySee(projectID, visibility string) bool {
	return v.own.Has(projectID) || visibility == domain.VisibilitySignedIn && v.mayBeOpened(projectID)
}

// Owner returns the names of a project and of the team that owns it. They are
// empty on a local server without a Hive.
func (v Viewer) Owner(projectID string) policy.ProjectOwner {
	return v.teams.Owner(projectID)
}

// mayBeOpened reports whether what a team opened counts for this user. It only
// does while the project has a team, which could close it again.
func (v Viewer) mayBeOpened(projectID string) bool {
	return v.signedIn && projectID != "" && (v.local || v.teams.HasProject(projectID))
}

// Projects returns the projects of the teams that player is a member of: they
// may open every build of these and change who else may. It leaves out what
// other teams opened, so a list of what a user may see needs that too.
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
