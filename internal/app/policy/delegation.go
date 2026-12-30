package policy

import (
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Capabilities to act for somebody else on the routes that take a context of
// workfort.common.v1.delegation. There is one for each operation. A grant names
// the service, the operation and one team: no wildcard, group, team, bundle or
// admin status gives any of them. The one that is acted for needs their own right
// as well.
const (
	CapDelegateRepoPreview = domain.CapDelegateRepoPreview
	CapDelegateRepoCreate  = domain.CapDelegateRepoCreate
	// Creating a repository implies none of these.
	CapDelegateWebhookCreate            = domain.CapDelegateWebhookCreate
	CapDelegateRepoConditionalDelete    = domain.CapDelegateRepoConditionalDelete
	CapDelegateWebhookConditionalDelete = domain.CapDelegateWebhookConditionalDelete
	// Nor these, and none of them implies another.
	CapDelegateImportStart  = domain.CapDelegateImportStart
	CapDelegateImportStatus = domain.CapDelegateImportStatus
	CapDelegateImportCancel = domain.CapDelegateImportCancel
	CapDelegateImportResume = domain.CapDelegateImportResume

	CapDelegateWorkflowPublish  = domain.CapDelegateWorkflowPublish
	CapDelegateWorkflowOpenPR   = domain.CapDelegateWorkflowOpenPR
	CapDelegateWorkflowUpdatePR = domain.CapDelegateWorkflowUpdatePR
	CapDelegateWorkflowMerge    = domain.CapDelegateWorkflowMerge
	CapDelegateWorkflowStatus   = domain.CapDelegateWorkflowStatus
	CapDelegateWorkflowRevoke   = domain.CapDelegateWorkflowRevoke

	delegatePrefix = "delegate:"
)

func isDelegation(capability string) bool { return strings.HasPrefix(capability, delegatePrefix) }

// checkDelegation refuses a grant to act for others that does not name one team,
// or that is not for services named one by one.
func (g Grant) checkDelegation(caps, principals []string, path string, issues *issueList) {
	if !slices.ContainsFunc(caps, isDelegation) {
		return
	}
	team := g.Scope[scopeTeam]
	if p, err := compilePattern(team); team == "" || err != nil || !p.literal() || strings.TrimSpace(team) != team {
		issues.failf("privileged_scoped", path+".scope", "%s: %q needs the scope key %q with the ID of one team, not a pattern", path, g.Permission, scopeTeam)
	}
	for _, pr := range principals {
		if !NamesOne(pr) || strings.TrimSpace(pr) != pr {
			issues.failf("privileged_scoped", path, "%s: %q is only for services that the rule names, not for %q", path, g.Permission, pr)
		}
	}
}

// MayDelegate reports whether c may use capability, one of those to act for
// others, for the team with this ID. c must be a service: people act for
// themselves. Only its ID counts, because it may have picked its username.
func (p *Policy) MayDelegate(c Caller, capability, teamID string) bool {
	if p == nil || teamID == "" || !actsForOthers(c, capability) {
		return false
	}
	return p.allows(Caller{Subject: c.Subject, Scopes: c.Scopes, Principal: c.Principal, exact: true}, capability, target{team: teamID})
}

// actsForOthers reports whether c is a service whose key covers capability. It gives
// no permission.
func actsForOthers(c Caller, capability string) bool {
	return isDelegation(capability) && c.Subject != "" && !c.Human && c.Principal.Kind != domain.PrincipalUser &&
		ScopeAllows(c.Scopes, capability)
}

// MayDelegateSomewhere reports whether MayDelegate is true for any team.
func (p *Policy) MayDelegateSomewhere(c Caller, capability string) bool {
	if p == nil || !actsForOthers(c, capability) {
		return false
	}
	// Each of these grants names one team.
	return slices.ContainsFunc(p.Combine, func(r Rule) bool {
		return slices.ContainsFunc(r.Grants, func(g Grant) bool { return p.MayDelegate(c, capability, g.Scope[scopeTeam]) })
	})
}

// MayCreateIn is MayCreateFor for a team whose project may not exist yet: then
// projectID is empty, and c needs the right for new projects of the team.
func (p *Policy) MayCreateIn(c Caller, repo, teamID, projectID string) bool {
	if p == nil || repo == "" || !p.teams.HasTeam(teamID) {
		return false
	}
	if projectID != "" {
		return p.teams.Owner(projectID).TeamID == teamID && p.MayCreateFor(c, repo, projectID)
	}
	return p.allows(c, CapRepoCreate, target{repo: repo, team: teamID})
}

// team returns the team with this ID in the last synced copy, or nil.
func (t *Teams) team(id string) *domain.Team {
	if t == nil || id == "" {
		return nil
	}
	i := slices.IndexFunc(t.dir.Teams, func(team domain.Team) bool { return team.ID == id })
	if i < 0 {
		return nil
	}
	return &t.dir.Teams[i]
}

// HasTeam reports whether Hive currently has a team with this ID.
func (t *Teams) HasTeam(id string) bool { return t.team(id) != nil && t.State() == TeamsActive }

// HasMember reports whether who currently counts as a member of the team with
// this ID.
func (t *Teams) HasMember(teamID string, who domain.Principal) bool {
	team := t.team(teamID)
	return team != nil && t.grants(team.Slug, who)
}

// Kinds reports whether Hive currently knows id as a person and as an agent. An
// ID that is both must not be trusted to be either.
func (t *Teams) Kinds(id string) (person, agent bool) {
	if t.State() != TeamsActive {
		return false, false
	}
	return t.people[id], t.agents[id]
}
