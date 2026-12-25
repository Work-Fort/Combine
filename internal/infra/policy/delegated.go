package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrProtected is returned when a delegated (policy:onboard) caller attempts a
// change reserved for policy:admin.
var ErrProtected = errors.New("change requires policy:admin")

// adminGroup is protected even when no rule references it.
const adminGroup = "admin"

// isPrivileged reports whether a rule grants anything a delegated admin may
// never hand out or take away.
func isPrivileged(caps []string) bool {
	return slices.Contains(caps, "*") || slices.ContainsFunc(caps, IsGlobalCapability) ||
		slices.ContainsFunc(caps, func(c string) bool { return slices.Contains(namedCapabilities, c) })
}

// NamesPrivileged reports whether a rule gives c "*", policy:*,
// agent-key:manage, bundle:act-for-user, bundle:upload-for-owner,
// repo:forge_admin, bundle:upload, bundle:read or bundle:promote, if only for
// some repositories, or a bundle that may give any of these. It ignores scopes,
// and counts teams by the names of their members, whether or not their grants
// are in force.
func (p *Policy) NamesPrivileged(c Caller) bool {
	if p == nil {
		return false
	}
	c = p.settle(c)
	groups := p.groupSet(c)
	names := func(principals []string) bool {
		return p.matchesPrincipal(principals, c, groups) ||
			slices.ContainsFunc(principals, func(pr string) bool {
				slug, ok := teamSlug(pr)
				return ok && (p.teams.names(slug, c.Subject) || p.teams.names(slug, c.Username))
			})
	}
	return slices.ContainsFunc(p.Combine, func(r Rule) bool { return isPrivileged(r.names()) && names(r.Principals) }) ||
		slices.ContainsFunc(p.privilegedAssignments(), func(a BundleAssignment) bool { return names(a.Principals) })
}

// protectingCapabilities protect the principals, groups and teams that a rule
// gives them to.
var protectingCapabilities = []string{
	"*", CapPolicyAdmin, CapPolicyOnboard, CapAgentKeyManage, CapActForUser, CapBundleUploadForOwner,
	CapRepoForgeAdmin, CapBundleUpload, CapBundleRead, CapBundlePromote,
}

// protectedPrincipals returns the groups "admin" and "super_admin" plus every
// group and team referenced by a rule that grants "*", policy:admin,
// policy:onboard, agent-key:manage, bundle:act-for-user,
// bundle:upload-for-owner, repo:forge_admin, bundle:upload, bundle:read or
// bundle:promote, or by an assignment of a bundle that may give any of these.
// direct are the other principals that those rules and assignments name,
// including wildcards but not "*".
func protectedPrincipals(policies ...*Policy) (groups, teams, direct map[string]bool) {
	direct = map[string]bool{}
	teams = map[string]bool{}
	groups = map[string]bool{adminGroup: true, SuperAdminGroup: true}
	protect := func(principals []string) {
		for _, pr := range principals {
			pr = strings.TrimSpace(pr)
			if g, ok := strings.CutPrefix(pr, groupPrefix); ok {
				groups[g] = true
			} else if slug, ok := teamSlug(pr); ok {
				teams[slug] = true
			} else if pr != "*" {
				direct[pr] = true
			}
		}
	}
	for _, p := range policies {
		for _, a := range p.privilegedAssignments() {
			protect(a.Principals)
		}
		for _, r := range p.Combine {
			if !slices.ContainsFunc(r.names(), func(c string) bool { return slices.Contains(protectingCapabilities, c) }) {
				continue
			}
			protect(r.Principals)
		}
	}
	return groups, teams, direct
}

// CheckDelegated verifies that every difference between old and proposed is one
// a policy:onboard caller may make. old must carry the bootstrap principals,
// teams and bundles, and proposed the bundles.
// Every error wraps ErrProtected.
func CheckDelegated(old, proposed *Policy, caller Caller) error {
	deny := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrProtected}, args...)...)
	}

	protected, protectedTeams, protectedDirect := protectedPrincipals(old, proposed)

	// Principals that a delegated admin may not add to or remove from anything.
	guarded := func(principal string) bool {
		if caller.is(principal) || slices.Contains(old.bootstrap.Admins, principal) ||
			slices.Contains(old.bootstrap.SuperAdmins, principal) {
			return true
		}
		for entry := range protectedDirect {
			if entry == principal || wildcardMatches(entry, principal) {
				return true
			}
		}
		for g := range protected {
			if slices.ContainsFunc(old.Groups[g], func(m string) bool {
				return m == principal || g != SuperAdminGroup && wildcardMatches(m, principal)
			}) {
				return true
			}
		}
		for slug := range protectedTeams {
			if old.teams.names(slug, principal) {
				return true
			}
		}
		return false
	}

	names := map[string]bool{}
	for n := range old.Groups {
		names[n] = true
	}
	for n := range proposed.Groups {
		names[n] = true
	}
	for name := range names {
		before, hadBefore := old.Groups[name]
		after, hasAfter := proposed.Groups[name]
		changed := symmetricDiff(before, after)
		if hadBefore == hasAfter && len(changed) == 0 {
			continue
		}
		if protected[name] {
			return deny("group %q is protected", name)
		}
		for _, m := range changed {
			if hasWildcard(m) {
				return deny("wildcard member %q is protected", m)
			}
			if guarded(m) {
				return deny("membership of %q is protected (yourself, a bootstrap admin, a member of a protected group or team, or named by a privileged rule)", m)
			}
		}
	}

	callerGroups := old.EffectiveGroups(caller)
	changedRules, err := ruleDiff(old.Combine, proposed.Combine)
	if err != nil {
		return err
	}
	changedAssignments, err := ruleDiff(old.BundleAssignments, proposed.BundleAssignments)
	if err != nil {
		return err
	}
	for _, a := range changedAssignments {
		if old.bundles.isPrivileged(a.Bundle) {
			return deny("assignments of bundle %q are protected: it is privileged or unknown", a.Bundle)
		}
		// Otherwise the same limits apply as to a rule for these principals.
		changedRules = append(changedRules, Rule{Principals: a.Principals})
	}
	for _, r := range changedRules {
		if isPrivileged(r.names()) {
			return deny("rules granting \"*\", policy:*, agent-key:manage, bundle:act-for-user, bundle:upload-for-owner, repo:forge_admin, bundle:upload, bundle:read or bundle:promote are protected")
		}
		for _, pr := range r.Principals {
			pr = strings.TrimSpace(pr)
			if pr == "*" {
				return deny("rules for every principal (\"*\") are protected")
			}
			if hasWildcard(pr) {
				return deny("rules for wildcard %q are protected", pr)
			}
			if g, ok := strings.CutPrefix(pr, "group:"); ok {
				if protected[g] {
					return deny("group %q is protected", g)
				}
				if slices.Contains(callerGroups, g) {
					return deny("you cannot change rules for your own group %q", g)
				}
				continue
			}
			if slug, ok := teamSlug(pr); ok {
				if protectedTeams[slug] {
					return deny("team %q is protected", slug)
				}
				if old.teams.lists(slug, caller.Principal) {
					return deny("you cannot change rules for your own team %q", slug)
				}
				continue
			}
			if guarded(pr) {
				return deny("rules for principal %q are protected", pr)
			}
		}
	}
	return nil
}

func symmetricDiff(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	for _, v := range b {
		if !slices.Contains(a, v) {
			out = append(out, v)
		}
	}
	return out
}

// ruleDiff returns the rules, or bundle assignments, added or removed between a
// and b. They are allow-only, so reordering them never changes a decision.
func ruleDiff[T any](a, b []T) ([]T, error) {
	count := map[string]int{}
	byKey := map[string]T{}
	for sign, rules := range map[int][]T{-1: a, 1: b} {
		for _, r := range rules {
			key, err := json.Marshal(r)
			if err != nil {
				return nil, fmt.Errorf("encode rule: %w", err)
			}
			count[string(key)] += sign
			byKey[string(key)] = r
		}
	}
	var out []T
	for key, n := range count {
		if n != 0 {
			out = append(out, byKey[key])
		}
	}
	return out, nil
}
