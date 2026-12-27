package policy

import (
	"fmt"
	"slices"
	"strings"
)

// TeamRightsWarning is about a rule or bundle assignment that gives a Hive team
// more than a delegated admin may grant.
type TeamRightsWarning struct {
	// Path names the rule or assignment in the shared structured form.
	Path    string
	Message string
}

// strong describes r if a delegated admin may not grant it because of what it
// is, or returns "". The branches of repositories are not looked at. The normal
// rights of a team on its own projects are not strong: to create repositories, and
// to push to branches that are not the default one. Neither is merging for the
// Leads of a project.
func (r right) strong() string {
	switch {
	case r.capability == CapRepoCreate, r.capability == capRepoWrite && r.ownRepos() && r.offDefault():
		return ""
	case r.capability == capPRMerge && slices.Contains(r.repos, scopeLead):
		return ""
	case isPrivileged([]string{r.capability}):
		return r.capability
	case r.checkDelegable() == nil:
		return ""
	case r.capability == capRepoWrite:
		return r.capability + " (not limited to named repositories and work branches)"
	case r.capability == capWebhookAdmin:
		return r.capability + " (not limited to named repositories)"
	}
	return r.capability
}

// offDefault reports whether the branches of r leave out the default one, as far
// as patterns can tell.
func (r right) offDefault() bool {
	return slices.ContainsFunc(r.branches, func(patterns []string) bool {
		return !slices.ContainsFunc(patterns, func(p string) bool { return p != branchNotDefault && !isWorkBranches(p) })
	})
}

// effectiveRights is rights without those that never apply because a scope has a
// key that does not narrow them.
func (r *Rule) effectiveRights() []right {
	if len(r.Grants) == 0 {
		return r.rights()
	}
	var out []right
	for _, g := range r.Grants {
		caps, _ := g.capabilities()
		for _, c := range caps {
			if plain, ok := g.expand(c, nil); ok {
				out = append(out, plain.rights()...)
			}
		}
	}
	return out
}

// effectiveRights is rights without those that never apply because of a scope.
func (b *Bundles) effectiveRights(a BundleAssignment) []right {
	if b == nil || b.bundles[a.Bundle] == nil {
		return nil
	}
	var out []right
	for _, g := range b.bundles[a.Bundle].grants {
		for _, c := range g.caps {
			keys := sharedCapabilityOf(c).scopeKeys
			anywhere := target{mode: modeAnywhere}
			if len(a.Scope) > 0 && isPrivilegedCapability(c) || !a.scope.matches(keys, anywhere) || !g.scope.matches(keys, anywhere) {
				continue
			}
			given := right{capability: c}
			given.narrow(g.grant.GetScope())
			given.narrow(a.Scope)
			out = append(out, given)
		}
	}
	return out
}

// TeamRightsWarnings lists the rules and bundle assignments of p, without
// Hive's central ones, that give a team strong rights: Combine does not check
// who adds members to a team. There is one for each team that an entry names, and
// one for an entry that gives everyone such rights on their teams' repositories.
// They change nothing about access.
func (p *Policy) TeamRightsWarnings() []TeamRightsWarning {
	if p == nil {
		return nil
	}
	var out []TeamRightsWarning
	add := func(path, name string, principals []string, rights []right) {
		var strong, own []string
		for _, r := range rights {
			s := r.strong()
			if s != "" && !slices.Contains(strong, s) {
				strong = append(strong, s)
			}
			if s != "" && r.ownRepos() && !slices.Contains(own, s) {
				own = append(own, s)
			}
		}
		if len(own) > 0 && slices.Contains(principals, "*") {
			out = append(out, TeamRightsWarning{Path: path, Message: fmt.Sprintf(
				"%s gives every team strong rights on the repositories of its projects: %s; Hive decides who is in a team, so give them to a group in Combine's policy instead",
				name, strings.Join(own, ", "))})
		}
		if len(strong) == 0 {
			return
		}
		var seen []string
		for _, pr := range principals {
			slug, ok := teamSlug(pr)
			if !ok || hasWildcard(slug) || slices.Contains(seen, slug) {
				continue
			}
			seen = append(seen, slug)
			out = append(out, TeamRightsWarning{Path: path, Message: fmt.Sprintf(
				"%s gives team %q strong rights: %s; Hive decides who is in a team, so give them to a group in Combine's policy instead",
				name, slug, strings.Join(strong, ", "))})
		}
	}
	for i := range p.Combine {
		r := &p.Combine[i]
		add(fmt.Sprintf("rules[%d]", i), fmt.Sprintf("combine[%d]", i), r.Principals, r.effectiveRights())
	}
	for i, a := range p.BundleAssignments {
		path := fmt.Sprintf("bundle_assignments[%d]", i)
		add(path, path+fmt.Sprintf(" (bundle %q)", a.Bundle), a.Principals, p.bundles.effectiveRights(a))
	}
	return out
}
