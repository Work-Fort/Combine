package policy

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/tailscale/hujson"
)

// Draft is a proposed policy document.
type Draft struct {
	// Policy is what the draft says, or nil if it cannot be decoded.
	Policy *Policy
	// Source is the document to store.
	Source []byte
	// Issues are the problems of the document alone, including those of its tests.
	Issues []*policyv1.ValidationIssue
	// CommentsDropped counts the comments that Source lost.
	CommentsDropped uint32
}

// Valid reports whether d has no issue that is an error.
func (d *Draft) Valid() bool {
	return d.Policy != nil && !hasErrors(d.Issues)
}

func hasErrors(issues []*policyv1.ValidationIssue) bool {
	return slices.ContainsFunc(issues, func(i *policyv1.ValidationIssue) bool { return i.GetSeverity() == severityError })
}

// NewDraft checks source, a whole document in HuJSON.
func NewDraft(source []byte) *Draft {
	d := &Draft{Source: source}
	p, issues, err := parse(source)
	if err != nil {
		d.Issues = []*policyv1.ValidationIssue{documentIssue(err)}
		return d
	}
	d.Policy, d.Issues = p, slices.Concat(issues, p.testIssues)
	return d
}

var linePattern = regexp.MustCompile(`line (\d+), column (\d+)`)

func documentIssue(err error) *policyv1.ValidationIssue {
	issue := &policyv1.ValidationIssue{Severity: severityError, Code: "invalid_document", Message: err.Error()}
	if m := linePattern.FindStringSubmatch(err.Error()); m != nil {
		line, lerr := strconv.ParseUint(m[1], 10, 32)
		column, cerr := strconv.ParseUint(m[2], 10, 32)
		if lerr == nil && cerr == nil {
			l, c := uint32(line), uint32(column)
			issue.Line, issue.Column = &l, &c
		}
	}
	return issue
}

// NewSharedDraft checks doc as a replacement for the groups, rules, bundle
// assignments and tests of p. The rest of the document of p stays.
func (p *Policy) NewSharedDraft(doc *policyv1.Policy) (*Draft, error) {
	next := &Policy{Groups: map[string][]string{}}
	var issues issueList

	// Paths count the groups of doc, but parse counts them by name.
	groupAt := map[string]int{}
	for i, g := range doc.GetGroups() {
		if _, dup := groupAt[g.GetName()]; dup {
			issues.failf("duplicate_group", fmt.Sprintf("groups[%d].name", i), "groups[%d]: duplicate group %q", i, g.GetName())
			continue
		}
		groupAt[g.GetName()] = i
		next.Groups[g.GetName()] = append([]string{}, g.GetMembers()...)
	}
	for i, r := range doc.GetRules() {
		rule := Rule{ID: r.GetId(), Description: r.GetDescription(), Principals: append([]string{}, r.GetPrincipals()...)}
		if len(r.GetGrants()) == 0 {
			issues.failf("empty_grants", fmt.Sprintf("rules[%d].grants", i), "rules[%d]: a rule needs at least one grant", i)
		}
		for j, g := range r.GetGrants() {
			grant := Grant{Permission: g.GetPermission(), Scope: g.GetScope()}
			if shared := grant.shared(); shared.GetPermission() != grant.Permission {
				issues.warnf(codeAlias, fmt.Sprintf("rules[%d].grants[%d].permission", i, j), "rules[%d].grants[%d]: %q is an older name of %q", i, j, grant.Permission, shared.GetPermission())
				grant.Permission = shared.GetPermission()
			}
			if grant.Permission == "*" && grant.unscoped() {
				grant.Scope = nil
			}
			rule.Grants = append(rule.Grants, grant)
		}
		next.Combine = append(next.Combine, p.plainForm(i, rule))
	}
	for _, a := range doc.GetBundleAssignments() {
		next.BundleAssignments = append(next.BundleAssignments, BundleAssignment{
			ID: a.GetId(), Bundle: a.GetBundle(), Principals: append([]string{}, a.GetPrincipals()...), Scope: a.GetScope(), Description: a.GetDescription(),
		})
	}
	for _, t := range doc.GetTests() {
		next.Tests = append(next.Tests, AssertionTest{
			Name: t.GetName(), Principal: t.GetPrincipal(), Resource: t.GetResource(), Allow: t.GetAllow(), Deny: t.GetDeny(),
		})
	}
	if hasErrors(issues) {
		return &Draft{Issues: issues}, nil
	}

	source, dropped, err := p.Update(next)
	if err != nil {
		return nil, err
	}
	d := NewDraft(source)
	d.CommentsDropped = dropped
	names := slices.Sorted(maps.Keys(next.Groups))
	for _, issue := range d.Issues {
		// Aliases were reported above. Combine itself may write them.
		if issue.GetCode() == codeAlias && !strings.HasPrefix(issue.GetPath(), "tests[") {
			continue
		}
		var n int
		if rest, ok := strings.CutPrefix(issue.GetPath(), "groups["); ok {
			num, field, _ := strings.Cut(rest, "]")
			if n, err = strconv.Atoi(num); err == nil && n < len(names) {
				issue.Path = fmt.Sprintf("groups[%d]%s", groupAt[names[n]], field)
			}
		}
		issues = append(issues, issue)
	}
	d.Issues = issues
	return d, nil
}

// plainForm returns rule i of a draft, which has grants, in the form to store. A
// rule whose grants did not change keeps the form that it has in p. Others get
// the form with capabilities if that says the same, because every client of the
// older policy API can read it.
func (p *Policy) plainForm(i int, rule Rule) Rule {
	same := func(r *Rule) bool { return grantsKey(r.sharedGrants()) == grantsKey(rule.sharedGrants()) }
	with := func(r *Rule) Rule {
		out := r.clone()
		out.ID, out.Description, out.Principals = rule.ID, rule.Description, rule.Principals
		return out
	}
	if rule.ID != "" {
		for j := range p.Combine {
			if r := &p.Combine[j]; r.ID == rule.ID {
				if same(r) {
					return with(r)
				}
				break
			}
		}
	}
	if i < len(p.Combine) && same(&p.Combine[i]) {
		return with(&p.Combine[i])
	}
	for j := range p.Combine {
		if r := &p.Combine[j]; slices.Equal(r.Principals, rule.Principals) && same(r) {
			return with(r)
		}
	}

	var issues issueList
	checked := rule.clone()
	checked.compileGrants(i, &issues)
	if len(issues) > 0 {
		return rule
	}
	plain := Rule{Repo: "*"}
	for n, g := range rule.Grants {
		repo := "*"
		if s, ok := g.Scope[scopeRepo]; ok {
			repo = s
		} else if s, ok := g.Scope[scopeBundle]; ok {
			repo = bundleTargetPrefix + s
		}
		capability := g.Permission
		if c, ok := capabilityNamed(capability); ok {
			capability = c
		} else if capability != "*" {
			return rule
		}
		if n > 0 && repo != plain.Repo {
			return rule
		}
		plain.Repo = repo
		if !slices.Contains(plain.Capabilities, capability) {
			plain.Capabilities = append(plain.Capabilities, capability)
		}
		if b, ok := g.Scope[scopeBranch]; ok && !slices.Contains(plain.Branches, b) {
			plain.Branches = append(plain.Branches, b)
		}
	}
	plain = with(&plain)
	compiled := plain.clone()
	compiled.compile(i, &issues)
	if hasErrors(issues) || !same(&plain) {
		return rule
	}
	return plain
}

// grantsKey identifies a set of grants, in any order.
func grantsKey(grants []*policyv1.Grant) string {
	var keys []string
	for _, g := range grants {
		// Map keys are sorted.
		data, err := json.Marshal(Grant{Permission: g.GetPermission(), Scope: g.GetScope()})
		if err != nil {
			return ""
		}
		keys = append(keys, string(data))
	}
	slices.Sort(keys)
	return strings.Join(slices.Compact(keys), "\n")
}

// CanonicalSource returns the policy document source as JSON for the older policy
// API: as Canonical does, or all of it if it is no longer valid.
func CanonicalSource(source string) (json.RawMessage, error) {
	if p, err := Parse([]byte(source)); err == nil {
		return p.Canonical()
	}
	std, err := hujson.Minimize([]byte(source))
	if err != nil {
		return nil, fmt.Errorf("read stored policy: %w", err)
	}
	return std, nil
}
