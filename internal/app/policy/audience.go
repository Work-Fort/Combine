package policy

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// This file works out who would have access to a repository that does not exist
// yet. It asks the rules that Combine enforces, not only who is in the team.

// audienceCapabilities are those that show something of a repository to whoever
// has one of them. Git lets people with repo:write and repo:admin read, too.
var audienceCapabilities = []string{
	"repo:read", capRepoWrite, capRepoAdmin, CapRepoForgeAdmin, "pr:read", "pr:write", capPRMerge, "issue:read", "issue:write", capWebhookAdmin,
}

// RepoCapabilities returns the capabilities whose holder may know that a repository exists.
func RepoCapabilities() []string {
	return append(slices.Clone(audienceCapabilities), CapTransferOffer, CapTransferImport, CapTransferPromote)
}

// contentCapabilities are those of audienceCapabilities that show the files.
var contentCapabilities = []string{"repo:read", capRepoWrite, capRepoAdmin}

// plannedProject stands for a project that does not exist yet. Hive's IDs have no
// spaces around them.
const plannedProject = " planned"

// capabilitySet is what someone may do with the repository.
type capabilitySet map[string]bool

func (s capabilitySet) content() bool {
	return slices.ContainsFunc(contentCapabilities, func(c string) bool { return s[c] })
}

// RepoAudience is everyone who would have access to a repository, and how.
type RepoAudience struct {
	teamID string
	// team has every member of the team, also those without access.
	team map[domain.Principal]capabilitySet
	// others are those outside the team that a rule, a group or the server's
	// settings name. The kind of a name that Combine doesn't know is empty.
	others map[domain.Principal]capabilitySet
	// open are name patterns and groups whose members can't be listed.
	open     map[string]capabilitySet
	everyone capabilitySet
	// fort counts everyone in Hive's teams.
	fort domain.AudienceCount
}

func countOne(c *domain.AudienceCount, who domain.Principal) {
	if who.Kind == domain.PrincipalAgent {
		c.Agents++
	} else {
		c.People++
	}
}

// Planned returns a copy of p for a repository that is to be created for a
// project of a team, as if it existed and the agents with the IDs in agents were
// in the team. projectID is empty for a project that doesn't exist yet. The copy
// must never decide about a call: planned agents have no rights.
func (p *Policy) Planned(repo, teamID, projectID string, agents []string) *Policy {
	if projectID == "" {
		projectID = plannedProject
	}
	dir, settings := p.teams.Directory()
	dir.Teams = slices.Clone(dir.Teams)
	for i := range dir.Teams {
		t := &dir.Teams[i]
		if t.ID != teamID {
			continue
		}
		t.Members = slices.Clone(t.Members)
		for _, id := range agents {
			who := domain.Principal{Kind: domain.PrincipalAgent, ID: id}
			if !slices.ContainsFunc(t.Members, func(m domain.TeamMember) bool { return m.Principal == who }) {
				t.Members = append(t.Members, domain.TeamMember{Principal: who, Username: id})
			}
		}
		if !slices.ContainsFunc(t.Projects, func(x domain.TeamProject) bool { return x.ID == projectID }) {
			t.Projects = append(slices.Clone(t.Projects), domain.TeamProject{ID: projectID})
		}
	}
	return p.WithTeams(NewTeams(p.teams != nil && p.teams.enabled, dir, settings)).
		WithRepos(&Repos{projects: map[string]string{repo: projectID}, defaults: map[string]string{repo: ""}, listed: true})
}

// Teams returns the teams that p is evaluated against.
func (p *Policy) Teams() *Teams { return p.teams }

// Audience returns who has access to repo, by a policy from Planned. people must
// be those of the same policy.
func (p *Policy) Audience(people *People, repo, teamID string) *RepoAudience {
	a := &RepoAudience{
		teamID: teamID, team: map[domain.Principal]capabilitySet{}, others: map[domain.Principal]capabilitySet{},
		open: map[string]capabilitySet{}, everyone: capabilitySet{},
	}
	seen := map[domain.Principal]bool{}
	for _, t := range p.teams.dir.Teams {
		for _, m := range t.Members {
			if !seen[m.Principal] {
				seen[m.Principal] = true
				countOne(&a.fort, m.Principal)
			}
			if t.ID != teamID {
				continue
			}
			caps := capabilitySet{}
			caller := people.member(m)
			for _, c := range audienceCapabilities {
				if p.Allows(caller, c, repo, "") {
					caps[c] = true
				}
			}
			a.team[m.Principal] = caps
		}
	}

	for _, c := range audienceCapabilities {
		for h := range p.hits(c, target{repo: repo}) {
			if h.own || h.lead {
				continue // for the team alone, or its Leads, which is asked above
			}
			// A grant that stopped because the bundles are too old comes back with
			// them, so it counts.
			for _, entry := range h.principals {
				p.audienceEntry(a, people, entry, c)
			}
		}
		for _, m := range slices.Concat(p.Groups[SuperAdminGroup], p.bootstrap.SuperAdmins) {
			a.addSuperAdmin(people, m, c)
		}
		for _, m := range p.bootstrap.Admins {
			a.addName(people, m, c)
		}
	}
	return a
}

// member returns m as Combine would see them with their strongest credential.
func (p *People) member(m domain.TeamMember) Caller {
	if c := p.Lookup(m.ID); c.Principal == m.Principal {
		return c
	}
	return Caller{Subject: m.ID, Principal: m.Principal, Human: m.Kind == domain.PrincipalUser}
}

// audienceEntry adds everyone whom entry, a principal of a rule, names.
func (p *Policy) audienceEntry(a *RepoAudience, people *People, entry, capability string) {
	if entry == "*" {
		a.everyone[capability] = true
		return
	}
	if slug, ok := teamSlug(entry); ok {
		if !hasWildcard(slug) {
			for _, m := range p.teams.membersOf(slug) {
				a.addOther(m.Principal, capability)
			}
		}
		return
	}
	group, ok := strings.CutPrefix(entry, groupPrefix)
	switch {
	case !ok:
		a.addName(people, entry, capability)
	case !hasWildcard(group):
		// The identity provider may put more people into a group of this name.
		add(a.open, entry, capability)
		for _, m := range p.Groups[group] {
			if group == SuperAdminGroup {
				a.addSuperAdmin(people, m, capability)
			} else {
				a.addName(people, m, capability)
			}
		}
	}
}

func add[K comparable](to map[K]capabilitySet, who K, capability string) {
	if to[who] == nil {
		to[who] = capabilitySet{}
	}
	to[who][capability] = true
}

func (a *RepoAudience) addOther(who domain.Principal, capability string) {
	if _, inTeam := a.team[who]; !inTeam {
		add(a.others, who, capability)
	}
}

// addName adds whoever has the ID or username name, or matches it if it is a
// pattern.
func (a *RepoAudience) addName(people *People, name, capability string) {
	if _, ok := wildcardPrefix(name); ok {
		add(a.open, name, capability)
		return
	}
	if !NamesOne(name) {
		return // matches nobody
	}
	who := people.Lookup(name).Principal
	if !who.Valid() {
		who = domain.Principal{ID: name}
	}
	a.addOther(who, capability)
}

// addSuperAdmin adds the person with the ID subject. Usernames and the IDs of
// agents and services make nobody a super admin.
func (a *RepoAudience) addSuperAdmin(people *People, subject, capability string) {
	if !NamesOne(subject) {
		return
	}
	if c := people.Lookup(subject); c.Principal.Valid() && (!c.Human || c.Subject != subject) {
		return
	}
	a.addOther(domain.Principal{Kind: domain.PrincipalUser, ID: subject}, capability)
}

// Everyone reports whether everyone who signs in sees something of the
// repository, and whether that includes its files.
func (a *RepoAudience) Everyone() (something, files bool) {
	return len(a.everyone) > 0, a.everyone.content()
}

// WholeTeam reports whether every member of the team can read the repository.
func (a *RepoAudience) WholeTeam() bool {
	for _, caps := range a.team {
		if !caps.content() {
			return false
		}
	}
	return len(a.team) > 0
}

// Team counts the members of the team who have access.
func (a *RepoAudience) Team() (n domain.AudienceCount) {
	for who, caps := range a.team {
		if len(caps) > 0 {
			countOne(&n, who)
		}
	}
	return n
}

// Others counts those outside the team who have access and whom the rules name.
// open reports whether there may be more, whom Combine can't list.
func (a *RepoAudience) Others() (n domain.AudienceCount, open bool) {
	for who := range a.others {
		countOne(&n, who)
	}
	return n, len(a.open) > 0
}

// Fort counts everyone in Hive's teams.
func (a *RepoAudience) Fort() domain.AudienceCount { return a.fort }

// Digest identifies the audience, for the kind of audience that was asked for: who
// has access, and how. Nothing else changes it, such as rules for other
// repositories.
func (a *RepoAudience) Digest(kind string) string {
	var lines []string
	line := func(caps capabilitySet, parts ...string) {
		if len(caps) > 0 {
			lines = append(lines, fmt.Sprintf("%q %q", parts, slices.Sorted(maps.Keys(caps))))
		}
	}
	line(a.everyone, "everyone")
	for _, list := range []map[domain.Principal]capabilitySet{a.team, a.others} {
		for who, caps := range list {
			line(caps, "one", who.Kind, who.ID)
		}
	}
	for entry, caps := range a.open {
		line(caps, "open", entry)
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(fmt.Sprintf("combine-audience-1\n%q %q\n%s", kind, a.teamID, strings.Join(lines, "\n"))))
	return "sha256:" + hex.EncodeToString(sum[:])
}
