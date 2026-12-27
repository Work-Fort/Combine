package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const groupPrefix = "group:"

// ErrInvalidWildcard is returned when a change adds a wildcard entry that
// cannot work.
var ErrInvalidWildcard = errors.New("invalid wildcard")

// hasWildcard reports whether entry contains a "*". Such an entry never matches
// a caller by equality.
func hasWildcard(entry string) bool { return strings.Contains(entry, "*") }

// wildcardPrefix returns the prefix that names must have to match entry, a
// trailing wildcard such as "ci-*". ok is false for every other entry,
// including malformed wildcards, which match nothing.
func wildcardPrefix(entry string) (prefix string, ok bool) {
	prefix, ok = strings.CutSuffix(entry, "*")
	if !ok || prefix == "" || hasWildcard(prefix) || strings.TrimSpace(entry) != entry ||
		isTeamRef(entry) || strings.HasPrefix(entry, groupPrefix) {
		return "", false
	}
	return prefix, true
}

// wildcardMatches reports whether entry is a wildcard that covers name, a
// subject or username. The wildcard must stand for at least one character.
func wildcardMatches(entry, name string) bool {
	prefix, ok := wildcardPrefix(entry)
	return ok && len(name) > len(prefix) && strings.HasPrefix(name, prefix) && !isTeamRef(name)
}

// matches reports whether a rule principal or group member names c, exactly or
// by wildcard. A username that the caller may have picked matches no wildcard.
// Super admins and bootstrap principals are never matched by wildcard.
func (c Caller) matches(entry string) bool {
	if c.is(entry) {
		return true
	}
	return !c.exact && (wildcardMatches(entry, c.Subject) || c.NameVouched && wildcardMatches(entry, c.Username))
}

// groupLists reports whether members, those of the named group, include c.
func groupLists(group string, members []string, c Caller) bool {
	if group == SuperAdminGroup {
		return c.subjectIn(members)
	}
	return slices.ContainsFunc(members, c.matches)
}

// principalWildcardProblem says why a rule principal is a malformed wildcard,
// or returns "".
func principalWildcardProblem(entry string) string {
	if entry == "*" {
		return ""
	}
	return wildcardProblem(entry)
}

// memberWildcardProblem is principalWildcardProblem for a member of group.
func memberWildcardProblem(group, entry string) string {
	if group == SuperAdminGroup && hasWildcard(entry) {
		return "super admins must be named individually"
	}
	return wildcardProblem(entry)
}

func wildcardProblem(entry string) string {
	if _, ok := wildcardPrefix(entry); ok || !hasWildcard(entry) {
		return ""
	}
	trimmed := strings.TrimSpace(entry)
	switch {
	case isTeamRef(trimmed), strings.HasPrefix(trimmed, groupPrefix):
		return "teams and groups must be named in full"
	case trimmed == "*":
		return "\"*\" alone is only allowed as a rule principal"
	}
	return "\"*\" is only allowed once, at the end of a name"
}

// principals returns the distinct principals of all rules and of the policy's own
// bundle assignments, in order.
func (p *Policy) principals() []string {
	var out []string
	for _, r := range p.Combine {
		out = append(out, missingFrom(out, r.Principals)...)
	}
	for _, a := range p.BundleAssignments {
		out = append(out, missingFrom(out, a.Principals)...)
	}
	return out
}

// Warnings lists the reasons why entries of p may grant nothing, and those that
// give a team strong rights.
func (p *Policy) Warnings() []string {
	out := p.IneffectiveWarnings()
	for _, w := range p.TeamRightsWarnings() {
		out = append(out, w.Message)
	}
	return out
}

// IneffectiveWarnings lists the reasons why entries of p may grant nothing.
func (p *Policy) IneffectiveWarnings() []string {
	if p == nil {
		return nil
	}
	return slices.Concat(p.TeamWarnings(), p.BundleWarnings(), p.WildcardWarnings())
}

// WildcardWarnings lists the malformed wildcards in p.
func (p *Policy) WildcardWarnings() []string {
	var out []string
	for _, pr := range p.principals() {
		if s := principalWildcardProblem(pr); s != "" {
			out = append(out, fmt.Sprintf("rule principal %q matches nothing: %s", pr, s))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Groups)) {
		for _, m := range missingFrom(nil, p.Groups[name]) {
			if s := memberWildcardProblem(name, m); s != "" {
				out = append(out, fmt.Sprintf("member %q of group %q matches nothing: %s", m, name, s))
			}
		}
	}
	return out
}

// CheckWildcards verifies the wildcards that proposed adds to old. Malformed
// ones already in old match nothing and are left alone, so that they never
// block other edits. Every error wraps ErrInvalidWildcard.
func CheckWildcards(old, proposed *Policy) error {
	for name, members := range proposed.Groups {
		for _, m := range missingFrom(old.Groups[name], members) {
			if s := memberWildcardProblem(name, m); s != "" {
				return fmt.Errorf("%w %q in group %q: %s", ErrInvalidWildcard, m, name, s)
			}
		}
	}
	for _, pr := range missingFrom(old.principals(), proposed.principals()) {
		if s := principalWildcardProblem(pr); s != "" {
			return fmt.Errorf("%w %q in a rule: %s", ErrInvalidWildcard, pr, s)
		}
	}
	return nil
}
