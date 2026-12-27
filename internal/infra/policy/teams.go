package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

const teamPrefix = "team:"

var (
	// ErrInvalidTeams is returned when a change adds a team reference that
	// cannot work.
	ErrInvalidTeams = errors.New("invalid team reference")

	errTeamSuperAdmin = errors.New("teams cannot be super admins; name people")
)

// teamSlug returns the slug of a "team:<slug>" principal.
func teamSlug(principal string) (string, bool) {
	return strings.CutPrefix(strings.TrimSpace(principal), teamPrefix)
}

func isTeamRef(name string) bool {
	_, ok := teamSlug(name)
	return ok
}

// TeamState says whether team grants are in force.
type TeamState string

// Team states.
const (
	TeamsOff         TeamState = "not_configured"
	TeamsNeverSynced TeamState = "never_synced"
	TeamsActive      TeamState = "active"
	TeamsStale       TeamState = "stale"
)

// maxClockSkew is how far in the future the last check may lie before it is
// distrusted, so that a stepped clock cannot extend grants.
const maxClockSkew = time.Minute

// Teams is the synced copy of Hive's teams. Its age counts at every
// evaluation, so grants stop on time however long a copy is held. A nil *Teams
// grants nothing.
type Teams struct {
	enabled  bool
	dir      domain.TeamDirectory
	settings domain.TeamSyncSettings
	members  map[string]map[domain.Principal]bool
	// ids holds the ID of every member of any team, and agents and people those of
	// each kind.
	ids, agents, people map[string]bool
	// owners maps project IDs to the owning team. It leaves out a project that
	// several teams list, so nobody gets access through it.
	owners map[string]projectOwner
}

type projectOwner struct {
	slug string
	ProjectOwner
}

// ProjectOwner names a project and the team that owns it, for display.
type ProjectOwner struct {
	ProjectName, TeamID, TeamDisplayName string
}

// NewTeams indexes dir. enabled is false when no Hive is configured.
func NewTeams(enabled bool, dir domain.TeamDirectory, settings domain.TeamSyncSettings) *Teams {
	t := &Teams{enabled: enabled, dir: dir, settings: settings, members: make(map[string]map[domain.Principal]bool, len(dir.Teams)), ids: map[string]bool{}, agents: map[string]bool{}, people: map[string]bool{}, owners: map[string]projectOwner{}}
	shared := map[string]bool{}
	for _, team := range dir.Teams {
		set := make(map[domain.Principal]bool, len(team.Members))
		for _, m := range team.Members {
			set[m.Principal] = true
			t.ids[m.ID] = true
			if m.Kind == domain.PrincipalAgent {
				t.agents[m.ID] = true
			} else {
				t.people[m.ID] = true
			}
		}
		t.members[team.Slug] = set
		for _, p := range team.Projects {
			if owner, ok := t.owners[p.ID]; shared[p.ID] || ok && owner.slug != team.Slug {
				shared[p.ID] = true
				delete(t.owners, p.ID)
				continue
			}
			t.owners[p.ID] = projectOwner{team.Slug, ProjectOwner{ProjectName: p.Name, TeamID: team.ID, TeamDisplayName: team.DisplayName}}
		}
	}
	return t
}

// LoadTeams reads the synced teams from the database. An unreadable copy counts
// as never synced until the next sync replaces it.
func LoadTeams(ctx context.Context, store Store, enabled bool) (*Teams, error) {
	settings, err := domain.LoadTeamSyncSettings(ctx, store)
	if err != nil {
		return nil, err
	}
	dir, err := store.GetTeamDirectory(ctx)
	if errors.Is(err, domain.ErrInvalidTeamDirectory) {
		log.Error("ignoring teams until the next Hive sync", "err", err)
		dir = &domain.TeamDirectory{LastError: err.Error()}
	} else if err != nil {
		return nil, err
	}
	return NewTeams(enabled, *dir, settings), nil
}

// State reports whether team grants are in force now.
func (t *Teams) State() TeamState {
	switch {
	case t == nil || !t.enabled:
		return TeamsOff
	case t.dir.CheckedAt.IsZero():
		return TeamsNeverSynced
	}
	if age := time.Since(t.dir.CheckedAt); age >= t.settings.StaleAfter || age < -maxClockSkew {
		return TeamsStale
	}
	return TeamsActive
}

// Directory returns the synced copy and the sync settings.
func (t *Teams) Directory() (domain.TeamDirectory, domain.TeamSyncSettings) {
	if t == nil {
		return domain.TeamDirectory{}, domain.TeamSyncSettings{}
	}
	return t.dir, t.settings
}

func (t *Teams) exists(slug string) bool {
	if t == nil {
		return false
	}
	_, ok := t.members[slug]
	return ok
}

// lists reports membership in the last synced copy, however old. Use it to
// protect a team, and grants to give its members anything.
func (t *Teams) lists(slug string, who domain.Principal) bool {
	return t != nil && who.Valid() && t.members[slug][who]
}

func (t *Teams) grants(slug string, who domain.Principal) bool {
	return t.lists(slug, who) && t.State() == TeamsActive
}

// Of returns the slugs of the teams that currently count for who.
func (t *Teams) Of(who domain.Principal) []string {
	out := []string{}
	if t == nil {
		return out
	}
	for _, team := range t.dir.Teams {
		if t.grants(team.Slug, who) {
			out = append(out, team.Slug)
		}
	}
	return out
}

// OwnsProject reports whether who currently counts as a member of the team that
// owns the project with this ID.
func (t *Teams) OwnsProject(who domain.Principal, projectID string) bool {
	if t == nil {
		return false
	}
	owner, ok := t.owners[projectID]
	return ok && t.grants(owner.slug, who)
}

// HasProject reports whether a team currently owns the project with this ID.
func (t *Teams) HasProject(projectID string) bool {
	if t == nil {
		return false
	}
	_, ok := t.owners[projectID]
	return ok && t.State() == TeamsActive
}

// Owner returns who owns a project. It is zero unless HasProject is true.
func (t *Teams) Owner(projectID string) ProjectOwner {
	if !t.HasProject(projectID) {
		return ProjectOwner{}
	}
	return t.owners[projectID].ProjectOwner
}

// ProjectsOf returns the sorted IDs of all projects for which OwnsProject is
// true.
func (t *Teams) ProjectsOf(who domain.Principal) []string {
	out := []string{}
	if t == nil {
		return out
	}
	for _, team := range t.dir.Teams {
		if !t.grants(team.Slug, who) {
			continue
		}
		for _, p := range team.Projects {
			if _, ok := t.owners[p.ID]; ok {
				out = append(out, p.ID)
			}
		}
	}
	slices.Sort(out)
	return out
}

// names reports whether principal, a subject or username in a policy, may refer
// to a member of the team. It only serves to protect members.
func (t *Teams) names(slug, principal string) bool {
	return slices.ContainsFunc(t.membersOf(slug), func(m domain.TeamMember) bool {
		return m.ID == principal || m.Username == principal
	})
}

// membersOf returns the members of a team in the last synced copy, however old.
func (t *Teams) membersOf(slug string) []domain.TeamMember {
	if t == nil {
		return nil
	}
	for _, team := range t.dir.Teams {
		if team.Slug == slug {
			return team.Members
		}
	}
	return nil
}

// hasMember reports whether id is the certificate name or OIDC subject of a
// member of any team, however old the copy is.
func (t *Teams) hasMember(id string) bool {
	return t != nil && t.ids[id]
}

// HasAgent reports whether id is the certificate name of an agent in any team,
// however old the copy is.
func (t *Teams) HasAgent(id string) bool { return t != nil && t.agents[id] }

// HasAgent reports whether id is the certificate name of an agent in any team
// that Combine knows from Hive.
func (p *Policy) HasAgent(id string) bool { return p != nil && p.teams.HasAgent(id) }

// problem describes why team grants are off or about to stop, or returns "".
func (t *Teams) problem() string {
	switch t.State() {
	case TeamsOff:
		return "team grants are off: Hive is not configured"
	case TeamsNeverSynced:
		return "team grants are off: teams have never been synced from Hive"
	case TeamsStale:
		return fmt.Sprintf("team grants have stopped: the last successful Hive check was at %s, over %s ago",
			t.dir.CheckedAt.UTC().Format(time.RFC3339), t.settings.StaleAfter)
	}
	if t.dir.LastError != "" {
		return fmt.Sprintf("the Hive sync is failing; team grants stop at %s unless it recovers",
			t.dir.CheckedAt.Add(t.settings.StaleAfter).UTC().Format(time.RFC3339))
	}
	return ""
}

// WithTeams returns a copy of p that evaluates team principals against t.
func (p *Policy) WithTeams(t *Teams) *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.teams = t
	return &cp
}

// teamRefs returns the slugs of all teams that rules and bundle assignments
// name, in order. It leaves
// out wildcards, which name no team.
func (p *Policy) teamRefs() []string {
	var out []string
	for _, pr := range p.principals() {
		if slug, ok := teamSlug(pr); ok && !hasWildcard(slug) && !slices.Contains(out, slug) {
			out = append(out, slug)
		}
	}
	return out
}

// TeamWarnings lists the reasons why teams named in p may grant nothing.
func (p *Policy) TeamWarnings() []string {
	if p == nil {
		return nil
	}
	refs := p.teamRefs()
	if len(refs) == 0 && !p.dependsOnOwner() {
		return nil
	}
	var out []string
	if s := p.teams.problem(); s != "" {
		out = append(out, s)
	}
	if st := p.teams.State(); st == TeamsActive || st == TeamsStale {
		for _, slug := range refs {
			if !p.teams.exists(slug) {
				out = append(out, fmt.Sprintf("team %q does not exist in Hive and grants nothing", slug))
			}
		}
	}
	return out
}

// CheckTeams verifies the team references that proposed adds to old. Those
// already in old are left alone, so that deleting a team in Hive never blocks
// other edits. Every error wraps ErrInvalidTeams.
func CheckTeams(t *Teams, old, proposed *Policy) error {
	for name, members := range proposed.Groups {
		if _, had := old.Groups[name]; !had && isTeamRef(name) {
			return fmt.Errorf("%w: group name %q: the %q prefix is reserved for teams", ErrInvalidTeams, name, teamPrefix)
		}
		for _, m := range missingFrom(old.Groups[name], members) {
			if isTeamRef(m) {
				return fmt.Errorf("%w: group %q: %q cannot be a group member; name the team in rules instead", ErrInvalidTeams, name, m)
			}
		}
	}
	for _, slug := range missingFrom(old.teamRefs(), proposed.teamRefs()) {
		switch st := t.State(); {
		case st == TeamsOff:
			return fmt.Errorf("%w: cannot add team %q: Hive is not configured (see --hive-url)", ErrInvalidTeams, slug)
		case st == TeamsNeverSynced:
			return fmt.Errorf("%w: cannot add team %q: teams have never been synced from Hive", ErrInvalidTeams, slug)
		case !t.exists(slug):
			return fmt.Errorf("%w: team %q does not exist in Hive", ErrInvalidTeams, slug)
		}
	}
	return nil
}
