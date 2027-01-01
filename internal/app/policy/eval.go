package policy

import (
	"iter"
	"maps"
	"slices"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// This file answers the questions of eval in workfort.policy.v1. It uses the
// matching of Can (Rule.gives, bundleHits and matchingPrincipal), so that the
// answers agree with what Combine enforces.

type matchMode int

const (
	// modeCall is the check of a call. Without a branch it asks about any
	// branch: pushes are checked again for each one.
	modeCall matchMode = iota
	// modeHere asks about exactly the given resource: a grant for some branches
	// does not match if no branch is given.
	modeHere
	// modeAnywhere asks whether there is any resource that matches.
	modeAnywhere
	// modeOutsideBranches asks about what is not on a branch, such as a tag: a
	// grant matches only if it is not limited to branches.
	modeOutsideBranches
)

// target is what a check is about. For web bundles, repo is a BundleTarget.
type target struct {
	repo, branch string
	mode         matchMode
	// project is the Hive project that a repository is created for.
	project string
	// team is the ID of the Hive team that the target belongs to.
	team string
	// own reports whether the target is the caller's own; without it, it is not.
	// assumeOwn leaves that to Policy.covers, because there is no caller yet.
	own       func() bool
	assumeOwn bool
	// assumeLead leaves it to Policy.isLead whether the caller is a Lead. Without
	// it or assumeOwn, nobody is.
	assumeLead bool
	// defaultBranch returns the default branch of repo, or "" if it is unknown.
	defaultBranch func() string
}

// hit is a grant that gives a capability on a target to principals.
type hit struct {
	principals []string
	source     func(matchedPrincipal string) *policyv1.GrantSource
	// stale is set if the grant has stopped because the bundles are too old.
	stale bool
	// own is set if the grant is only for the caller's own repositories. Then
	// Policy.covers must decide about capability on target.
	own bool
	// lead is the same for the repositories of projects that the caller leads.
	lead       bool
	capability string
	target     target
}

// Reasons for a denied decision.
const (
	deniedNoGrant      = "no_grant"
	deniedBundlesStale = "bundles_stale"
	deniedTeamUnknown  = "team_membership_unknown"
)

// SharedPermission returns the capability that name, canonical or an alias,
// stands for. ok is false if there is none.
func SharedPermission(name string) (capability string, ok bool) {
	return capabilityNamed(name)
}

// SharedPermissionName returns the canonical shared name of capability.
func SharedPermissionName(capability string) string { return sharedName(capability) }

// IsScopeKey reports whether key can narrow a capability.
func IsScopeKey(key string) bool {
	return slices.ContainsFunc(sharedScopeKeys, func(k *policyv1.ScopeKey) bool { return k.GetKey() == key })
}

// satisfiable reports whether scopes that all apply can match the same resource,
// as the contract decides it. Patterns for the same key must be equal, apart from
// any "*", or one of them is a literal that all others match. So two different
// wildcard patterns do not count, although some value may match both.
func satisfiable(scopes ...scopeMatcher) bool {
	byKey := map[string][]*pattern{}
	lead := slices.ContainsFunc(scopes, func(s scopeMatcher) bool { p := s[scopeRepo]; return p != nil && p.text == scopeLead })
	for _, scope := range scopes {
		for key, p := range scope {
			if key == scopeRepo && lead && p.text == scopeSelf {
				continue // a Lead's project is one of their own team
			}
			if key == scopeRepo && p.text != scopeLead && !repoTargets.reachedBy(p.text) {
				return false
			}
			if p.text != "*" {
				byKey[key] = append(byKey[key], p)
			}
		}
	}
	for _, patterns := range byKey {
		// All are compared with one, whatever their order: a literal if there is any.
		one := patterns[0]
		if i := slices.IndexFunc(patterns, (*pattern).literal); i >= 0 {
			one = patterns[i]
		}
		literal := one.literal()
		for _, p := range patterns {
			if p.text != one.text && (!literal || isCallerScope(p.text) || !p.Match(one.text)) {
				return false
			}
		}
	}
	return true
}

// reaches reports whether the repo pattern of r matches any target that
// capability is checked on.
func (r *Rule) reaches(capability string) bool {
	if r.Repo == "*" {
		return true
	}
	keys := sharedCapabilityOf(capability).scopeKeys
	return slices.Contains(keys, scopeRepo) && (r.Repo == scopeLead || repoTargets.reachedBy(r.Repo)) ||
		slices.Contains(keys, scopeBundle) && bundleTargets.reachedBy(r.Repo)
}

// givesEverything reports whether g, in the shared form, gives every capability
// that is not explicitOnly, on everything: "*", or CapPolicyAdmin without a scope,
// also if it is for every service.
func givesEverything(g *policyv1.Grant) bool {
	switch g.GetPermission() {
	case "*":
		return true
	case sharedName(CapPolicyAdmin), "*:" + CapPolicyAdmin:
		return len(g.GetScope()) == 0
	}
	return false
}

// grantsOf returns the grants of r, in the shared form, that give capability on t.
func (r *Rule) grantsOf(capability string, t target) []*policyv1.Grant {
	if len(r.Grants) > 0 {
		return r.scopedGrantsOf(capability, t)
	}
	if t.mode == modeAnywhere && !r.reaches(capability) || t.mode != modeAnywhere && !r.gives(capability, t) {
		return nil
	}
	return slices.DeleteFunc(r.sharedGrants(), func(g *policyv1.Grant) bool {
		if g.GetPermission() != sharedName(capability) && (!givesEverything(g) || explicitOnly(capability)) {
			return true
		}
		if t.mode == modeAnywhere {
			return false
		}
		pattern, limited := g.GetScope()[scopeBranch]
		if !limited || t.branch == "" && t.mode == modeCall {
			return false
		}
		i := slices.Index(r.Branches, pattern)
		return t.branch == "" || !r.branchGlobs[i].onBranch(t)
	})
}

// scopedGrantsOf is grantsOf for a rule that has Grants. Each of its expanded
// rules is one capability of one grant.
func (r *Rule) scopedGrantsOf(capability string, t target) []*policyv1.Grant {
	var out []*policyv1.Grant
	for i := range r.expanded {
		e := &r.expanded[i]
		g := r.Grants[e.grant]
		if t.mode == modeAnywhere {
			if !ruleGrants(e, capability) || !e.reaches(capability) {
				continue
			}
		} else if !e.gives(capability, t) || t.mode == modeHere && t.branch == "" && len(e.Branches) > 0 {
			continue
		}
		out = append(out, g.shared())
	}
	return out
}

// People are the principals that Combine knows, by the name that eval shows.
type People struct {
	list   []Candidate
	byName map[string]Caller
}

// Candidate is a principal that eval can ask about.
type Candidate struct {
	Name   string
	Caller Caller
}

// NewPeople returns the people in list. Their names must be distinct. aliases
// are other names that Lookup finds; a name in list wins over them.
func NewPeople(list []Candidate, aliases map[string]Caller) *People {
	p := &People{list: list, byName: maps.Clone(aliases)}
	if p.byName == nil {
		p.byName = map[string]Caller{}
	}
	for _, c := range list {
		p.byName[c.Name] = c.Caller
	}
	return p
}

// Lookup returns the caller that name stands for. An unknown name is someone who
// has not connected yet. "*" is anyone at all, and a wildcard such as "ci-*" any
// name that it matches.
func (p *People) Lookup(name string) Caller {
	if c, ok := p.byName[name]; ok {
		return c
	}
	if name == "*" {
		return Caller{} // matched by "*" alone
	}
	if prefix, ok := wildcardPrefix(name); ok {
		// No entry can name this, so only wildcards that cover every match do.
		name = prefix + "\x00"
	}
	// Human, because a super admin may be listed before signing in.
	return Caller{Subject: name, Username: name, NameVouched: true, Human: true}
}

// NamesOne reports whether name can only be the name of one principal, not a
// wildcard, group or team.
func NamesOne(name string) bool {
	return name != "" && !hasWildcard(name) && !isTeamRef(name) && !strings.HasPrefix(name, groupPrefix)
}

// Names returns every principal and group member that p names, exactly or by
// wildcard, without groups and teams.
func (p *Policy) Names() map[string]bool {
	out := map[string]bool{}
	add := func(list []string) {
		for _, name := range list {
			if !isTeamRef(name) && !strings.HasPrefix(name, groupPrefix) {
				out[name] = true
			}
		}
	}
	add(p.bootstrap.Admins)
	add(p.bootstrap.SuperAdmins)
	for _, members := range p.Groups {
		add(members)
	}
	for i := range p.Combine {
		add(p.Combine[i].Principals)
	}
	for _, a := range slices.Concat(p.BundleAssignments, p.centralAssignments()) {
		add(a.Principals)
	}
	return out
}

// Evaluator answers eval questions about one resource.
type Evaluator struct {
	pol      *Policy
	people   *People
	resource map[string]string
	anywhere bool

	// groups finds the policy groups that may list a name, and wildGroups are
	// those with wildcards. They only save looking through every group.
	groups     map[string][]string
	wildGroups []string
}

// NewEvaluator returns an Evaluator of p for people. resource maps scope keys to
// values. With anywhere set it is ignored, and any resource will do.
func NewEvaluator(p *Policy, people *People, resource map[string]string, anywhere bool) *Evaluator {
	e := &Evaluator{pol: p, people: people, resource: resource, anywhere: anywhere, groups: map[string][]string{}}
	for name, members := range p.Groups {
		if isTeamRef(name) {
			continue
		}
		wild := false
		for _, m := range members {
			if hasWildcard(m) {
				wild = true
			} else {
				e.groups[m] = append(e.groups[m], name)
			}
		}
		if wild {
			e.wildGroups = append(e.wildGroups, name)
		}
	}
	return e
}

// groupSet is Policy.groupSet for a settled caller without token groups.
func (e *Evaluator) groupSet(c Caller) map[string]struct{} {
	set := map[string]struct{}{}
	for _, name := range []string{c.Subject, c.Username} {
		for _, g := range e.groups[name] {
			if groupLists(g, []string{name}, c) {
				set[g] = struct{}{}
			}
		}
	}
	for _, g := range e.wildGroups {
		if _, in := set[g]; !in && groupLists(g, e.pol.Groups[g], c) {
			set[g] = struct{}{}
		}
	}
	return set
}

// targetOf returns the target of a check of capability on exactly resource, which
// maps scope keys to values.
func targetOf(capability string, resource map[string]string) target {
	// Checks never name what does not narrow the capability.
	t := target{mode: modeHere}
	for _, key := range sharedCapabilityOf(capability).scopeKeys {
		value := resource[key]
		switch {
		case value == "":
		case key == scopeRepo:
			t.repo = value
		case key == scopeBranch:
			t.branch = value
		case key == scopeBundle:
			t.repo = bundleTargetPrefix + value
		case key == scopeTeam:
			t.team = value
		}
	}
	return t
}

// hits returns every grant that gives capability on the resource, rules first.
func (e *Evaluator) hits(capability string) []hit {
	t := target{mode: modeAnywhere}
	if !e.anywhere {
		t = targetOf(capability, e.resource)
	}
	return slices.Collect(e.pol.hits(capability, t))
}

// hits yields every grant that gives capability on t, those of rules first.
func (p *Policy) hits(capability string, t target) iter.Seq[hit] {
	t = p.withDefaultBranch(t)
	t.assumeOwn = true
	return func(yield func(hit) bool) {
		for i := range p.Combine {
			r := &p.Combine[i]
			for _, g := range r.grantsOf(capability, t) {
				if !yield(hit{own: !givesEverything(g) && ownOnly(capability, g.GetScope()), lead: leadOnly(g.GetScope()), capability: capability, target: t, principals: r.Principals, source: func(matched string) *policyv1.GrantSource {
					return &policyv1.GrantSource{Kind: "rule", Rule: r.sourceName(i), MatchedPrincipal: matched, Grant: g}
				}}) {
					return
				}
			}
		}
		p.bundleHits(capability, t)(yield)
	}
}

// builtin returns the sources outside rules and bundles: super admins and the
// deprecated bootstrap admins.
func (e *Evaluator) builtin(c Caller, capability string) []*policyv1.GrantSource {
	if explicitOnly(capability) {
		return nil
	}
	var out []*policyv1.GrantSource
	add := func(kind, matched string) {
		out = append(out, &policyv1.GrantSource{Kind: kind, MatchedPrincipal: matched, Grant: &policyv1.Grant{Permission: "*"}})
	}
	if e.pol.IsSuperAdmin(c) {
		if c.subjectIn(e.pol.Groups[SuperAdminGroup]) {
			add("super_admin", groupPrefix+SuperAdminGroup)
		}
		if c.subjectIn(e.pol.bootstrap.SuperAdmins) {
			add("super_admin", c.Subject)
		}
	}
	if i := slices.IndexFunc(e.pol.bootstrap.Admins, c.is); i >= 0 {
		add("bootstrap", e.pol.bootstrap.Admins[i])
	}
	return out
}

func (e *Evaluator) decide(name string, c Caller, capability string, hits []hit) *policyv1.EvalDecision {
	c = e.pol.settle(c)
	groups := e.groupSet(c)
	d := &policyv1.EvalDecision{Principal: name, Permission: sharedName(capability), Sources: e.builtin(c, capability)}
	stale, unclear := false, false
	for _, h := range hits {
		matched := e.pol.matchingPrincipal(h.principals, c, groups)
		switch {
		case matched == "":
			unclear = unclear || !h.stale && len(e.pol.unresolvedTeams(h.principals)) > 0
		case h.stale:
			stale = stale || e.pol.covers(h, c) == yes
		default:
			switch e.pol.covers(h, c) {
			case yes:
				d.Sources = append(d.Sources, h.source(matched))
			case unknown:
				unclear = true
			case no:
				unclear = unclear || e.pol.teams.State() != TeamsActive
			}
		}
	}
	switch d.Allowed = len(d.Sources) > 0; {
	case d.Allowed:
	case stale:
		d.DeniedReason = deniedBundlesStale
	case unclear:
		d.DeniedReason = deniedTeamUnknown
	default:
		d.DeniedReason = deniedNoGrant
	}
	return d
}

// unresolvedTeams returns the teams among principals if Combine cannot tell who
// is in them now.
func (p *Policy) unresolvedTeams(principals []string) []string {
	var out []string
	for _, pr := range principals {
		if slug, ok := teamSlug(pr); ok && !hasWildcard(slug) && p.teams.State() != TeamsActive {
			out = append(out, pr)
		}
	}
	return out
}

// May decides whether the named principal may exercise capability.
func (e *Evaluator) May(name, capability string) *policyv1.EvalDecision {
	return e.decide(name, e.people.Lookup(name), capability, e.hits(capability))
}

// Everything decides every capability for the named principal.
func (e *Evaluator) Everything(name string) []*policyv1.EvalDecision {
	c := e.people.Lookup(name)
	out := make([]*policyv1.EvalDecision, 0, len(sharedCapabilities))
	for _, s := range sharedCapabilities {
		out = append(out, e.decide(name, c, s.capability, e.hits(s.capability)))
	}
	return out
}

// WhoMay returns the decisions of all principals that may exercise capability
// and whose name contains query, ignoring case, by name.
//
// A grant to "*" is the principal "*": it does not list everyone, unless it is for
// their own repositories, or those of projects they lead, only, which depends on
// who asks. A wildcard is
// listed as written, beside the known names that it matches. A team that Combine
// cannot resolve is "team:<slug>".
func (e *Evaluator) WhoMay(capability, query string) []*policyv1.EvalDecision {
	query = strings.ToLower(query)
	wanted := func(name string) bool { return strings.Contains(strings.ToLower(name), query) }
	hits := e.hits(capability)

	var out []*policyv1.EvalDecision
	consider := func(name string, c Caller) {
		if !wanted(name) {
			return
		}
		d := e.decide(name, c, capability, hits)
		if name == "*" && d.Allowed || slices.ContainsFunc(d.Sources, func(s *policyv1.GrantSource) bool {
			return s.GetMatchedPrincipal() != "*" ||
				!givesEverything(s.GetGrant()) && callerBound(capability, s.GetGrant().GetScope(), s.GetAssignmentScope())
		}) {
			out = append(out, d)
		}
	}
	for _, c := range e.people.list {
		consider(c.Name, c.Caller)
	}
	for name := range e.pol.Names() {
		_, known := e.people.byName[name]
		if _, wild := wildcardPrefix(name); known || hasWildcard(name) && !wild && name != "*" {
			continue // listed already, or matches nothing
		}
		consider(name, e.people.Lookup(name))
	}

	teams := map[string]bool{}
	for _, h := range hits {
		for _, team := range e.pol.unresolvedTeams(h.principals) {
			slug, _ := teamSlug(team)
			name := teamPrefix + slug
			if h.stale || h.own || h.lead || teams[name] || !wanted(name) {
				continue
			}
			teams[name] = true
			out = append(out, e.team(name, capability, hits))
		}
	}
	slices.SortFunc(out, func(a, b *policyv1.EvalDecision) int { return strings.Compare(a.GetPrincipal(), b.GetPrincipal()) })
	return out
}

// team is the decision for an unresolved team: what its members would get.
func (e *Evaluator) team(name, capability string, hits []hit) *policyv1.EvalDecision {
	d := &policyv1.EvalDecision{Principal: name, Allowed: true, Permission: sharedName(capability)}
	for _, h := range hits {
		if h.stale || h.own || h.lead {
			continue // the team may own nothing
		}
		i := slices.IndexFunc(h.principals, func(pr string) bool { return strings.TrimSpace(pr) == name })
		if i < 0 {
			i = slices.Index(h.principals, "*")
		}
		if i >= 0 {
			d.Sources = append(d.Sources, h.source(h.principals[i]))
		}
	}
	return d
}
