package policy

import (
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// Severities and codes of validation issues (docs/policy-v1.md in Proto).
const (
	severityError   = "error"
	severityWarning = "warning"

	codeAlias = "alias"
)

// issueList collects the problems of a document. Paths are those of the shared
// structured form, where "combine" is called "rules".
type issueList []*policyv1.ValidationIssue

func (l *issueList) addf(severity, code, path, format string, args ...any) {
	*l = append(*l, &policyv1.ValidationIssue{Severity: severity, Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

func (l *issueList) failf(code, path, format string, args ...any) {
	l.addf(severityError, code, path, format, args...)
}

func (l *issueList) warnf(code, path, format string, args ...any) {
	l.addf(severityWarning, code, path, format, args...)
}

// Grant is one permission of a rule, narrowed by Scope if it has any. Permission
// is a shared name such as "combine:repo:write", its alias "repo:write", a
// wildcard such as "combine:*:read", or "*".
type Grant struct {
	Permission string            `json:"permission"`
	Scope      map[string]string `json:"scope,omitempty"`
}

// capabilityNamed looks up a capability by its shared name or its alias.
func capabilityNamed(name string) (string, bool) {
	name = strings.TrimPrefix(name, sharedService+":")
	_, known := KnownCapabilities[name]
	return name, known
}

// capabilities returns what g names: "*" alone, or known capabilities. Wildcards
// never name a privileged capability by its resource, or one that is
// explicitOnly.
func (g Grant) capabilities() ([]string, error) {
	if g.Permission == "*" {
		return []string{"*"}, nil
	}
	if c, ok := capabilityNamed(g.Permission); ok {
		return []string{c}, nil
	}
	caps, err := bundleCapabilities(g.Permission)
	if err == nil && len(caps) == 0 {
		err = fmt.Errorf("no permission of %s has this name", sharedService)
	}
	return caps, err
}

// unscoped reports whether g is for everything: every value of its scope is "*".
func (g Grant) unscoped() bool {
	for _, v := range g.Scope {
		if v != "*" {
			return false
		}
	}
	return true
}

// shared returns g with its shared name.
func (g Grant) shared() *policyv1.Grant {
	out := &policyv1.Grant{Permission: g.Permission, Scope: g.Scope}
	if c, ok := capabilityNamed(g.Permission); ok {
		out.Permission = sharedName(c)
	}
	if g.Permission == "*" && g.unscoped() {
		out.Scope = nil
	}
	return out
}

// names returns the capabilities that r names, whatever their scope, to decide
// who may change it. A permission that it cannot resolve counts as "*".
func (r *Rule) names() []string {
	if len(r.Grants) == 0 {
		return r.Capabilities
	}
	var out []string
	for _, g := range r.Grants {
		caps, err := g.capabilities()
		if err != nil {
			caps = []string{"*"}
		}
		out = append(out, caps...)
	}
	return out
}

// sourceName is how the source of a grant names r, which is rule i.
func (r *Rule) sourceName(i int) string {
	if r.ID != "" {
		return r.ID
	}
	return fmt.Sprintf("rules[%d]", i)
}

// plainRules returns the rules of p with those that have Grants expanded into
// rules for a repository pattern, the only form that is evaluated.
func (p *Policy) plainRules() iter.Seq[*Rule] {
	return func(yield func(*Rule) bool) {
		for i := range p.Combine {
			r := &p.Combine[i]
			if len(r.Grants) == 0 {
				if !yield(r) {
					return
				}
				continue
			}
			for j := range r.expanded {
				if !yield(&r.expanded[j]) {
					return
				}
			}
		}
	}
}

// compileGrants validates the grants of rule i and expands them.
func (r *Rule) compileGrants(i int, issues *issueList) {
	for j, g := range r.Grants {
		path := fmt.Sprintf("rules[%d].grants[%d]", i, j)
		before := len(*issues)
		caps := g.check(path, issues)
		g.checkDelegation(caps, r.Principals, path, issues)
		if slices.ContainsFunc((*issues)[before:], func(i *policyv1.ValidationIssue) bool { return i.GetSeverity() == severityError }) {
			continue
		}
		for _, c := range caps {
			if rule, ok := g.expand(c, r.Principals); ok {
				rule.grant = j
				r.expanded = append(r.expanded, rule)
			}
		}
	}
}

// check validates g and returns the capabilities that it names.
func (g Grant) check(path string, issues *issueList) []string {
	caps, err := g.capabilities()
	if err != nil {
		issues.failf("unknown_permission", path+".permission", "%s: unknown permission %q: %v", path, g.Permission, err)
		return nil
	}
	exact, named := capabilityNamed(g.Permission)
	if named && exact == g.Permission {
		issues.warnf(codeAlias, path+".permission", "%s: %q is an older name of %q", path, g.Permission, sharedName(exact))
	}
	for _, key := range slices.Sorted(maps.Keys(g.Scope)) {
		at := path + ".scope"
		if !slices.ContainsFunc(sharedScopeKeys, func(k *policyv1.ScopeKey) bool { return k.GetKey() == key }) {
			issues.failf("unknown_scope_key", at, "%s: unknown scope key %q", path, key)
			continue
		}
		if _, err := compileScope(map[string]string{key: g.Scope[key]}); err != nil {
			issues.failf("invalid_pattern", at, "%s: %v", path, err)
			continue
		}
		if g.Permission == "*" {
			if !g.unscoped() {
				issues.failf("privileged_scoped", at, "%s: \"*\" must not have a scope; name the permissions instead", path)
				break
			}
			continue
		}
		privileged := slices.ContainsFunc(caps, isPrivilegedCapability)
		if privileged && (!named || len(sharedCapabilityOf(exact).scopeKeys) == 0) {
			issues.failf("privileged_scoped", at, "%s: %q is privileged and must not have a scope", path, g.Permission)
			break
		}
		if slices.ContainsFunc(caps, func(c string) bool { return slices.Contains(sharedCapabilityOf(c).scopeKeys, key) }) {
			continue
		}
		if privileged {
			issues.failf("unknown_scope_key", at, "%s: the scope key %q does not narrow %q", path, key, g.Permission)
		} else {
			issues.warnf("unknown_scope_key", at, "%s: grants nothing, because the scope key %q does not narrow %q", path, key, g.Permission)
		}
	}
	return caps
}

// expand returns the plain rule for one capability of g. ok is false if the scope
// has a key that does not narrow the capability: such a grant never applies.
func (g Grant) expand(capability string, principals []string) (rule Rule, ok bool) {
	rule = Rule{Repo: "*", Principals: principals, Capabilities: []string{capability}}
	if capability == "*" {
		return rule, g.unscoped()
	}
	keys := sharedCapabilityOf(capability).scopeKeys
	for key, pattern := range g.Scope {
		if !slices.Contains(keys, key) {
			return Rule{}, false
		}
		switch key {
		case scopeRepo:
			rule.Repo = pattern
		case scopeBundle:
			rule.Repo = bundleTargetPrefix + pattern
		case scopeBranch:
			rule.Branches = []string{pattern}
		case scopeTeam:
			rule.team = pattern
		default:
			return Rule{}, false
		}
	}
	// check compiled the patterns before.
	var err error
	if rule.Repo != "*" {
		if rule.repoGlob, err = compilePattern(rule.Repo); err != nil {
			return Rule{}, false
		}
	}
	for _, b := range rule.Branches {
		g, err := compilePattern(b)
		if err != nil {
			return Rule{}, false
		}
		rule.branchGlobs = append(rule.branchGlobs, g)
	}
	return rule, true
}
