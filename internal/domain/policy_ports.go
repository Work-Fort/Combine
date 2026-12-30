package domain

import "context"

// Capabilities that the core asks about by name.
const (
	// CapRepoCreate allows creating repositories, in a team if it is limited to one.
	CapRepoCreate = "repo:create"
	// CapActForUser allows a service to name the user it acts for.
	CapActForUser = "bundle:act-for-user"
	// CapDelegateRepoPreview and CapDelegateRepoCreate allow a service to ask on
	// behalf of somebody else what a new repository would be, and to create it.
	CapDelegateRepoPreview = "delegate:repo-preview"
	CapDelegateRepoCreate  = "delegate:repo-create"
)

// Policies is the port to the rules and teams in force.
type Policies interface {
	// Current returns one copy of the rules and the teams. Everything that belongs
	// to one decision must ask the same copy, and no copy may outlive its request.
	//
	// If they can't be read, it is the last copy, or one that allows nobody
	// anything. A server without a policy on purpose is another case: only there do
	// the access levels of collaborators apply, which the callers of this port check.
	Current(ctx context.Context) Rules
	// Latest is Current, but it never answers from memory if it can read the
	// database. Decisions that must not use rights of a moment ago take it.
	Latest(ctx context.Context) Rules
	// In returns the port to what tx, a transaction, sees. It asks nobody else, so
	// nobody counts as a Lead there.
	In(tx Store) Policies
}

// Rules is one copy of the rules and teams. Without a policy, it allows nothing.
// A username that belongs to somebody else never counts for a caller.
type Rules interface {
	// Allows reports whether c may use a capability on a branch of a repository.
	// repo and branch may be empty.
	Allows(c Caller, capability, repo, branch string) bool
	// MayCreateFor reports whether c may create repo for a project.
	MayCreateFor(c Caller, repo, projectID string) bool
	// MaySetProject reports whether c may move repo to a project, or to none if
	// projectID is empty: it needs rights on the repository and in the team of the
	// project, both by this copy.
	MaySetProject(c Caller, repo, projectID string) bool
	// MayCreateIn is MayCreateFor for a team, whose project may not exist yet.
	MayCreateIn(c Caller, repo, teamID, projectID string) bool
	// MayDelegate reports whether the service c, and its key, may act for others in
	// a team.
	MayDelegate(c Caller, capability, teamID string) bool
	// MayDelegateSomewhere reports whether MayDelegate is true for any team.
	MayDelegateSomewhere(c Caller, capability string) bool
	// CanDelegate reports whether c is a service whose key covers capability, so that
	// a setup grant can count for it. It is no permission.
	CanDelegate(c Caller, capability string) bool

	// HasAgent reports whether id is an agent in Hive, however old the copy is.
	HasAgent(id string) bool
	// Kinds reports whether Hive knows id as a person and as an agent now.
	Kinds(id string) (person, agent bool)
	// HasTeam reports whether Hive has a team with this ID now.
	HasTeam(teamID string) bool
	// HasMember reports whether who counts as a member of a team now.
	HasMember(teamID string, who Principal) bool
	// HasProject reports whether exactly one team owns the project now.
	HasProject(projectID string) bool
	// Owner returns who owns a project. It is zero unless HasProject is true.
	Owner(projectID string) ProjectOwner
	// OwnsProject reports whether who is in the team that owns a project now.
	OwnsProject(who Principal, projectID string) bool
	// ProjectsOf returns the sorted IDs of the projects for which OwnsProject is
	// true.
	ProjectsOf(who Principal) []string

	// Person returns the person with this ID as if they were signed in, but without
	// the groups of their token.
	Person(ctx context.Context, id string) (Caller, error)
	// Audience works out who would have access to a repository that doesn't exist
	// yet.
	Audience(ctx context.Context, r NewRepo) (RepoAudience, error)
}

// ProjectOwner names a project and the team that owns it, for display.
type ProjectOwner struct {
	ProjectName, TeamID, TeamDisplayName string
}

// NewRepo is a repository that is to be created in a team.
type NewRepo struct {
	Name, TeamID string
	// ProjectID is empty for a project that doesn't exist yet.
	ProjectID string
	// Agents are the IDs of agents that count as if they were in the team already.
	Agents []string
}

// RepoAudience is everyone who would have access to a repository, and how.
type RepoAudience interface {
	// Everyone reports whether everyone who signs in sees something of the
	// repository, and whether that includes its files.
	Everyone() (something, files bool)
	// WholeTeam reports whether every member of the team can read the repository.
	WholeTeam() bool
	// Team counts the members of the team who have access.
	Team() AudienceCount
	// Others counts those outside the team who have access and whom the rules
	// name. open reports whether there may be more, whom Combine can't list.
	Others() (n AudienceCount, open bool)
	// Fort counts everyone in Hive's teams.
	Fort() AudienceCount
	// Digest identifies the audience, for the kind of audience that was asked for.
	Digest(kind string) string
}

// AudienceCount counts the people and agents of an audience.
type AudienceCount struct{ People, Agents int }
