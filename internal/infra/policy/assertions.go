package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ErrAssertions is returned when the tests in a policy document fail or are
// invalid.
var ErrAssertions = errors.New("policy tests")

// AssertionTest is a test in the policy document: Principal, the name or ID of
// one user or agent, must have every permission in Allow and none in Deny on
// Resource, which maps scope keys to values.
type AssertionTest struct {
	Name      string            `json:"name,omitempty"`
	Principal string            `json:"principal"`
	Resource  map[string]string `json:"resource,omitempty"`
	Allow     []string          `json:"allow,omitempty"`
	Deny      []string          `json:"deny,omitempty"`
}

// parseTests decodes and validates the tests of a document.
func (p *Policy) parseTests(raw json.RawMessage) {
	issues := &p.testIssues
	if err := decodeStrict(raw, &p.Tests); err != nil {
		p.Tests = nil
		issues.failf("invalid_document", "tests", "decode tests: %v", err)
		return
	}
	for i, t := range p.Tests {
		at := fmt.Sprintf("tests[%d]", i)
		pr := t.Principal
		if strings.TrimSpace(pr) == "" || strings.TrimSpace(pr) != pr || hasWildcard(pr) || isTeamRef(pr) || strings.HasPrefix(pr, groupPrefix) {
			issues.failf("invalid_principal", at+".principal", "%s: principal %q must be the name or ID of one user or agent", at, pr)
		}
		for _, key := range slices.Sorted(maps.Keys(t.Resource)) {
			if !slices.ContainsFunc(sharedScopeKeys, func(k *policyv1.ScopeKey) bool { return k.GetKey() == key }) {
				issues.failf("unknown_scope_key", at+".resource", "%s: unknown scope key %q", at, key)
			} else if t.Resource[key] == "" {
				issues.failf("invalid_resource", at+".resource", "%s: the value of %q is empty", at, key)
			}
		}
		if len(t.Allow)+len(t.Deny) == 0 {
			issues.failf("empty_test", at, "%s: name at least one permission in allow or deny", at)
		}
		for _, list := range []struct {
			field string
			names []string
		}{{"allow", t.Allow}, {"deny", t.Deny}} {
			for j, name := range list.names {
				path := fmt.Sprintf("%s.%s[%d]", at, list.field, j)
				if c, ok := capabilityNamed(name); !ok {
					issues.failf("unknown_permission", path, "%s: unknown permission %q", path, name)
				} else if c == name {
					issues.warnf(codeAlias, path, "%s: %q is an older name of %q", path, name, sharedName(c))
				}
			}
		}
	}
}

// RunAssertions runs the tests in the document of p against its rules, groups,
// teams and bundles. Bootstrap principals count for nothing, because they are not
// part of the document.
func (p *Policy) RunAssertions() []*policyv1.AssertionResult {
	var out []*policyv1.AssertionResult
	for i, t := range p.Tests {
		c := p.teams.callerNamed(t.Principal)
		run := func(names []string, want bool) {
			for _, name := range names {
				capability, _ := capabilityNamed(name)
				sources := p.sources(c, capability, t.Resource)
				out = append(out, &policyv1.AssertionResult{
					TestIndex: uint32(i), TestName: t.Name, Principal: t.Principal, Resource: t.Resource, //nolint:gosec // far below the limit
					Permission: sharedName(capability), WantAllowed: want,
					Allowed: len(sources) > 0, Passed: want == (len(sources) > 0), Sources: sources,
				})
			}
		}
		run(t.Allow, true)
		run(t.Deny, false)
	}
	return out
}

// TestsProblem returns why the tests in the document of p are invalid, if they
// are. The error wraps ErrAssertions.
func (p *Policy) TestsProblem() error {
	for _, issue := range p.testIssues {
		if issue.GetSeverity() == severityError {
			return fmt.Errorf("%w: %s", ErrAssertions, issue.GetMessage())
		}
	}
	return nil
}

// CheckAssertions validates and runs the tests in the document of p, which must
// carry teams and bundles. Every error wraps ErrAssertions.
func (p *Policy) CheckAssertions() error {
	if err := p.TestsProblem(); err != nil {
		return err
	}
	var failed []string
	for _, r := range p.RunAssertions() {
		if !r.GetPassed() {
			failed = append(failed, DescribeAssertion(r))
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%w failed: %s", ErrAssertions, strings.Join(failed, "; "))
	}
	return nil
}

// DescribeAssertion says what one check of a test expects.
func DescribeAssertion(r *policyv1.AssertionResult) string {
	verb := "must not have"
	if r.GetWantAllowed() {
		verb = "must have"
	}
	s := fmt.Sprintf("tests[%d]", r.GetTestIndex())
	if r.GetTestName() != "" {
		s += fmt.Sprintf(" (%s)", r.GetTestName())
	}
	s += fmt.Sprintf(": %q %s %s", r.GetPrincipal(), verb, r.GetPermission())
	for _, key := range slices.Sorted(maps.Keys(r.GetResource())) {
		s += fmt.Sprintf(" %s=%s", key, r.GetResource()[key])
	}
	return s
}

// callerNamed returns the caller that a test means by name: a member of a team,
// by ID or else by a username that only one has, or anyone else. If the name is
// listed as a super admin, it counts as that person.
func (t *Teams) callerNamed(name string) Caller {
	c := Caller{Subject: name, Username: name, NameVouched: true, Human: true}
	if t == nil {
		return c
	}
	byName := map[domain.Principal]bool{}
	for _, team := range t.dir.Teams {
		for _, m := range team.Members {
			if m.ID == name {
				c.Principal = m.Principal
				return c
			}
			if m.Username == name {
				byName[m.Principal] = true
			}
		}
	}
	if len(byName) == 1 {
		for pr := range byName {
			c.Subject, c.Principal = pr.ID, pr
		}
	}
	return c
}

// sources returns every grant in the document that lets c exercise capability on
// resource. Unlike in Can, a grant with a scope key that resource lacks does not
// count, so one for some branches never looks like one for all.
func (p *Policy) sources(c Caller, capability string, resource map[string]string) []*policyv1.GrantSource {
	c = p.settle(c)
	groups := p.groupSet(c)
	keys := sharedCapabilityOf(capability).scopeKeys

	var out []*policyv1.GrantSource
	if !explicitOnly(capability) && p.WithBootstrap(Bootstrap{}).IsSuperAdmin(c) {
		out = append(out, &policyv1.GrantSource{Kind: "super_admin", MatchedPrincipal: groupPrefix + SuperAdminGroup})
	}
	for i := range p.Combine {
		r := &p.Combine[i]
		matched := p.matchingPrincipal(r.Principals, c, groups)
		if matched == "" {
			continue
		}
		for _, g := range r.sharedGrants() {
			caps, err := Grant{Permission: g.GetPermission()}.capabilities()
			if err != nil || !slices.Contains(caps, capability) && (g.GetPermission() != "*" || explicitOnly(capability)) {
				continue
			}
			scope, err := compileScope(g.GetScope())
			if err != nil || !scope.matchesResource(keys, resource) {
				continue
			}
			out = append(out, &policyv1.GrantSource{Kind: "rule", Rule: r.sourceName(i), MatchedPrincipal: matched, Grant: g})
		}
	}
	for _, s := range p.bundleGrants(c, groups, capability, resource[scopeRepo], resource[scopeBranch], false).Sources {
		if scopeWithin(s.GetGrant().GetScope(), resource) && scopeWithin(s.GetAssignmentScope(), resource) {
			out = append(out, s)
		}
	}
	return out
}

// scopeWithin reports whether resource has every key of scope.
func scopeWithin(scope, resource map[string]string) bool {
	for key := range scope {
		if resource[key] == "" {
			return false
		}
	}
	return true
}

// NeedsHive reports whether rules or bundle assignments of p depend on teams or
// bundles, which only the server knows.
func (p *Policy) NeedsHive() bool {
	return len(p.BundleAssignments) > 0 || len(p.teamRefs()) > 0
}
