package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain"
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
		slices.ContainsFunc(caps, func(c string) bool { return slices.Contains(namedCapabilities, c) || slices.Contains(repoTransfers, c) })
}

// NamesPrivileged reports whether a rule gives c "*", policy:*,
// agent-key:manage, bundle:act-for-user, bundle:upload-for-owner,
// repo:forge_admin, bundle:upload, bundle:read, bundle:promote or
// build_receipt:verify or revision_transfer:*, if only for some repositories, or a bundle that may give any of these. It ignores scopes,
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
	CapRepoForgeAdmin, CapBundleUpload, CapBundleRead, CapBundlePromote, CapBuildReceiptVerify,
	CapTransferOffer, CapTransferFetch, CapTransferImport, CapTransferPromote,
	CapDelegateRepoPreview, CapDelegateRepoCreate, CapDelegateWebhookCreate,
	CapDelegateRepoConditionalDelete, CapDelegateWebhookConditionalDelete,
	CapDelegateImportStart, CapDelegateImportStatus, CapDelegateImportCancel, CapDelegateImportResume,
	CapDelegateWorkflowPublish, CapDelegateWorkflowOpenPR, CapDelegateWorkflowUpdatePR, CapDelegateWorkflowMerge, CapDelegateWorkflowStatus, CapDelegateWorkflowRevoke,
}

// adminCapabilities make their holders admins, whose ordinary groups, teams and
// rules are protected as a whole.
var adminCapabilities = []string{"*", CapPolicyAdmin, CapPolicyOnboard, CapAgentKeyManage}

// IdentityLookup finds stored identities. Both methods return
// domain.ErrIdentityNotFound if there is none.
type IdentityLookup interface {
	GetIdentityByID(ctx context.Context, id string) (*domain.Identity, error)
	GetIdentityByUsername(ctx context.Context, username string) (*domain.Identity, error)
}

// aliases finds the names and IDs that stand for the same identity.
type aliases struct {
	ctx   context.Context
	store IdentityLookup
	known map[string][]string
	// err is the first failed lookup. Nothing decided after it counts.
	err error
}

// of returns name and every ID and username of the identities that it may refer
// to. An unknown name only stands for itself.
func (a *aliases) of(name string) []string {
	if out, ok := a.known[name]; ok {
		return out
	}
	out := []string{name}
	if a.store != nil && a.err == nil {
		for _, find := range []func(context.Context, string) (*domain.Identity, error){a.store.GetIdentityByID, a.store.GetIdentityByUsername} {
			ident, err := find(a.ctx, name)
			if errors.Is(err, domain.ErrIdentityNotFound) {
				continue
			} else if err != nil {
				a.err = fmt.Errorf("look up %q: %w", name, err)
				break
			}
			out = append(out, missingFrom(append(out, ""), []string{ident.ID, ident.Username})...)
		}
	}
	a.known[name] = out
	return out
}

// protection is a set of protected principals.
type protection struct {
	aliases *aliases
	// groups and teams are those that a privileged rule or assignment names.
	groups, teams map[string]bool
	// names holds every name and ID of the principals, and wildcards the valid
	// wildcards among them.
	names, wildcards map[string]bool
}

// protect collects the principals to which policies give one of capabilities, or
// a bundle for which privileged is true, with the members of their groups and
// teams. It adds the caller, bootstrap principals, and the groups "admin" and
// "super_admin". A rule for "*" protects nobody.
func protect(names *aliases, capabilities []string, privileged func(*Bundles, string) bool, caller Caller, policies ...*Policy) *protection {
	s := &protection{
		aliases: names,
		groups:  map[string]bool{adminGroup: true, SuperAdminGroup: true},
		teams:   map[string]bool{}, names: map[string]bool{}, wildcards: map[string]bool{},
	}
	s.add(caller.Subject, caller.Username)
	principals := func(list []string) {
		for _, pr := range list {
			if groups := groupNames(pr); len(groups) > 0 {
				for _, g := range groups {
					s.groups[g] = true
				}
			} else if slug, ok := teamSlug(pr); ok {
				s.teams[slug] = true
			} else {
				s.add(strings.TrimSpace(pr))
			}
		}
	}
	for _, p := range policies {
		s.add(p.bootstrap.Admins...)
		s.add(p.bootstrap.SuperAdmins...)
		for _, a := range slices.Concat(p.BundleAssignments, p.centralAssignments()) {
			if privileged(p.bundles, a.Bundle) {
				principals(a.Principals)
			}
		}
		for _, r := range p.Combine {
			if slices.ContainsFunc(r.names(), func(c string) bool { return slices.Contains(capabilities, c) }) {
				principals(r.Principals)
			}
		}
	}
	for _, p := range policies {
		for g := range s.groups {
			for _, m := range p.Groups[g] {
				// Wildcards make nobody a super admin.
				if g != SuperAdminGroup || !hasWildcard(m) {
					s.add(m)
				}
			}
		}
		for slug := range s.teams {
			for _, m := range p.teams.membersOf(slug) {
				s.add(m.ID, m.Username)
			}
		}
	}
	return s
}

// add protects principals that are not groups or teams. Malformed wildcards
// match nobody, so they protect nobody.
func (s *protection) add(principals ...string) {
	for _, pr := range principals {
		if _, ok := wildcardPrefix(pr); ok {
			s.wildcards[pr] = true
		} else if pr != "" && !hasWildcard(pr) {
			for _, name := range s.aliases.of(pr) {
				s.names[name] = true
			}
		}
	}
}

// covers reports whether entry, a group member or a principal that is not a
// group or team, may apply to a protected principal.
func (s *protection) covers(entry string) bool {
	if prefix, ok := wildcardPrefix(entry); ok {
		for name := range s.names {
			if wildcardMatches(entry, name) {
				return true
			}
		}
		for w := range s.wildcards {
			other, _ := wildcardPrefix(w)
			if strings.HasPrefix(prefix, other) || strings.HasPrefix(other, prefix) {
				return true
			}
		}
		return false
	}
	if entry == "" || hasWildcard(entry) {
		return false
	}
	return slices.ContainsFunc(s.aliases.of(entry), func(name string) bool {
		if s.names[name] {
			return true
		}
		for w := range s.wildcards {
			if wildcardMatches(w, name) {
				return true
			}
		}
		return false
	})
}

// coversTeam reports whether a team has a protected member.
func (s *protection) coversTeam(t *Teams, slug string) bool {
	return s.teams[slug] || slices.ContainsFunc(t.membersOf(slug), func(m domain.TeamMember) bool {
		return s.covers(m.ID) || s.covers(m.Username)
	})
}

// groupNames returns the group that a "group:<name>" principal names, also as
// written if there are spaces around it, or nil for any other principal.
func groupNames(principal string) []string {
	g, ok := strings.CutPrefix(strings.TrimSpace(principal), groupPrefix)
	if !ok {
		return nil
	}
	out := []string{g}
	if raw, ok := strings.CutPrefix(principal, groupPrefix); ok && raw != g {
		out = append(out, raw)
	}
	return out
}

// CheckDelegated verifies that every difference between old and proposed is one
// a policy:onboard caller may make. They may not change a group, rule or bundle
// assignment that applies to an admin before or after the change, nor anything
// that is privileged, or gives pr:merge, repo:admin, or repo:write or
// webhook:admin without the limits of checkDelegable. Adding a member to a group
// counts as giving what the group has; removing one does not. Of the rest of the
// document, they may only add tests and change comments. CheckDelegatedBranches
// checks what depends on the repositories.
//
// old must carry the bootstrap principals, teams and bundles, and proposed the
// bundles. store finds the other names of an identity; without it, names are
// compared as written. Errors wrap ErrProtected, except store failures.
func CheckDelegated(ctx context.Context, store IdentityLookup, old, proposed *Policy, caller Caller) error {
	names := &aliases{ctx: ctx, store: store, known: map[string][]string{}}
	err := checkDelegated(names, old, proposed, caller)
	if names.err != nil {
		return names.err
	}
	return err
}

func checkDelegated(names *aliases, old, proposed *Policy, caller Caller) error {
	deny := func(format string, args ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{ErrProtected}, args...)...)
	}

	if err := checkDelegatedRest(old, proposed, deny); err != nil {
		return err
	}

	// Those that a delegated admin may not add to or remove from anything.
	guarded := protect(names, protectingCapabilities, (*Bundles).isPrivileged, caller, old, proposed)
	// Those whose groups and teams are protected too.
	admins := protect(names, adminCapabilities, (*Bundles).isAdmin, caller, old, proposed)

	callerGroups := old.EffectiveGroups(caller)
	checkGroup := func(name string) error {
		switch {
		case guarded.groups[name]:
			return deny("group %q is protected", name)
		case slices.Contains(callerGroups, name):
			return deny("you cannot change your own group %q or its rules", name)
		case slices.ContainsFunc(slices.Concat(old.Groups[name], proposed.Groups[name]), admins.covers):
			return deny("group %q is protected: it applies to an admin", name)
		}
		return nil
	}

	groups := slices.Concat(slices.Collect(maps.Keys(old.Groups)), slices.Collect(maps.Keys(proposed.Groups)))
	slices.Sort(groups)
	for _, name := range slices.Compact(groups) {
		before, hadBefore := old.Groups[name]
		after, hasAfter := proposed.Groups[name]
		changed := symmetricDiff(before, after)
		if hadBefore == hasAfter && len(changed) == 0 {
			continue
		}
		for _, m := range changed {
			if hasWildcard(m) {
				return deny("wildcard member %q is protected", m)
			}
			if guarded.covers(m) {
				return deny("membership of %q is protected (yourself, a bootstrap admin, a member of a protected group or team, or named by a privileged rule)", m)
			}
		}
		if err := checkGroup(name); err != nil {
			return err
		}
	}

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
			return deny("rules granting \"*\", policy:*, agent-key:manage, bundle:act-for-user, bundle:upload-for-owner, delegate:*, repo:forge_admin, bundle:upload, bundle:read, bundle:promote, build_receipt:verify or revision_transfer:* are protected")
		}
		for _, entry := range r.Principals {
			pr := strings.TrimSpace(entry)
			if pr == "*" {
				return deny("rules for every principal (\"*\") are protected")
			}
			if hasWildcard(pr) {
				return deny("rules for wildcard %q are protected", pr)
			}
			if groups := groupNames(entry); len(groups) > 0 {
				for _, g := range groups {
					if err := checkGroup(g); err != nil {
						return err
					}
				}
				continue
			}
			if slug, ok := teamSlug(pr); ok {
				if guarded.teams[slug] {
					return deny("team %q is protected", slug)
				}
				if old.teams.lists(slug, caller.Principal) {
					return deny("you cannot change rules for your own team %q", slug)
				}
				if admins.coversTeam(old.teams, slug) {
					return deny("team %q is protected: an admin is a member", slug)
				}
				continue
			}
			if guarded.covers(pr) {
				return deny("rules for principal %q are protected", pr)
			}
		}
	}
	given, err := changedRights(old, proposed)
	if err != nil {
		return err
	}
	for _, r := range given {
		if err := r.checkDelegable(); err != nil {
			return err
		}
	}
	return nil
}

// checkDelegatedRest checks what is not a group, rule or bundle assignment: the
// tests, and the keys that Combine does not know.
func checkDelegatedRest(old, proposed *Policy, deny func(string, ...any) error) error {
	if old.Tests == nil && old.TestsProblem() != nil {
		return deny("the policy's tests cannot be read, and saving would remove them")
	}
	left := map[string]int{}
	for _, t := range proposed.Tests {
		key, err := json.Marshal(t)
		if err != nil {
			return fmt.Errorf("encode test: %w", err)
		}
		left[string(key)]++
	}
	for i, t := range old.Tests {
		key, err := json.Marshal(t)
		if err != nil {
			return fmt.Errorf("encode test: %w", err)
		}
		if left[string(key)]--; left[string(key)] < 0 {
			return deny("tests[%d] (%q) is protected: you can only add tests", i, t.Name)
		}
	}

	before, err := old.otherKeys()
	if err != nil {
		return deny("the current policy document cannot be read: %v", err)
	}
	after, err := proposed.otherKeys()
	if err != nil {
		return deny("the policy document cannot be read: %v", err)
	}
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if !slices.Equal(before[key], after[key]) {
			return deny("key %q of the document is protected", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[key]; !ok {
			return deny("key %q of the document is protected", key)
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
