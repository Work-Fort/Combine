package policy

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Combine/internal/domain"
)

// This file applies Hive's shared permission bundles (docs/policy-v1.md in
// Proto). Bundles reach principals through Hive's central assignments and the
// bundle_assignments of Combine's own policy. Both only add to the rules.

const (
	// centralPrefix marks Hive's central assignments where sources are named.
	centralPrefix = "hive:"
	rolePrefix    = "role:"
)

// ErrInvalidBundles is returned when a change adds a bundle assignment that
// cannot work.
var ErrInvalidBundles = errors.New("invalid bundle assignment")

// ErrScopedBundle is the ErrInvalidBundles for a scope on a privileged bundle.
var ErrScopedBundle = fmt.Errorf("%w", ErrInvalidBundles)

// BundleAssignment gives one of Hive's bundles to principals. Scope narrows
// every grant of the bundle, in addition to the grant's own scope.
type BundleAssignment struct {
	ID          string            `json:"id,omitempty"`
	Bundle      string            `json:"bundle"`
	Principals  []string          `json:"principals"`
	Scope       map[string]string `json:"scope,omitempty"`
	Description string            `json:"description,omitempty"`

	scope scopeMatcher
}

func (a BundleAssignment) equal(b BundleAssignment) bool {
	return a.ID == b.ID && a.Bundle == b.Bundle && a.Description == b.Description &&
		slices.Equal(a.Principals, b.Principals) && maps.Equal(a.Scope, b.Scope)
}

// scopeMatcher is a compiled scope: every key must match.
type scopeMatcher map[string]*pattern

func compileScope(scope map[string]string) (scopeMatcher, error) {
	m := make(scopeMatcher, len(scope))
	for _, key := range slices.Sorted(maps.Keys(scope)) {
		if strings.TrimSpace(scope[key]) == "" {
			return nil, fmt.Errorf("scope %q: pattern must not be empty", key)
		}
		g, err := compilePattern(scope[key])
		if err != nil {
			return nil, fmt.Errorf("scope %q: invalid pattern %q: %w", key, scope[key], err)
		}
		m[key] = g
	}
	return m, nil
}

// matches reports whether every key of m is one of keys, those that narrow the
// checked capability, and matches t. A key that is not supported is never ignored.
func (m scopeMatcher) matches(keys []string, t target) bool {
	for key, pattern := range m {
		if !slices.Contains(keys, key) {
			return false
		}
		if t.mode == modeAnywhere {
			continue
		}
		if key == scopeBranch && t.mode == modeOutsideBranches {
			if !pattern.everything() {
				return false
			}
			continue
		}
		matches := pattern.Match
		value := ""
		switch key {
		case scopeRepo:
			value = t.repo
			matches = func(string) bool { return pattern.onRepo(t) }
		case scopeBranch:
			value = t.branch
			matches = func(string) bool { return pattern.onBranch(t) }
		}
		if value == "" && key == scopeBranch && t.mode == modeCall {
			continue
		}
		if value == "" || !matches(value) {
			return false
		}
	}
	return true
}

// parseAssignments validates and compiles the bundle_assignments of a policy.
func parseAssignments(list []BundleAssignment, issues *issueList) {
	ids := map[string]bool{}
	for i := range list {
		a := &list[i]
		at := fmt.Sprintf("bundle_assignments[%d]", i)
		failf := func(code, field, format string, args ...any) {
			issues.failf(code, at+field, at+": "+format, args...)
		}
		if a.ID != "" {
			if strings.TrimSpace(a.ID) != a.ID || strings.HasPrefix(a.ID, centralPrefix) {
				failf("invalid_id", ".id", "invalid id %q: it must not start with %q or have spaces around it", a.ID, centralPrefix)
			}
			if ids[a.ID] {
				failf("duplicate_id", ".id", "duplicate id %q", a.ID)
			}
			ids[a.ID] = true
		}
		if a.Bundle == "" || strings.TrimSpace(a.Bundle) != a.Bundle {
			failf("unknown_bundle", ".bundle", "bundle name is required, without spaces around it")
		}
		if err := checkPrincipals(a.Principals); err != nil {
			issues.failf("empty_principals", at+principalPath(err), "%s%v", at, err)
		}
		for _, key := range slices.Sorted(maps.Keys(a.Scope)) {
			if !slices.ContainsFunc(sharedScopeKeys, func(k *policyv1.ScopeKey) bool { return k.GetKey() == key }) {
				failf("unknown_scope_key", ".scope", "unknown scope key %q", key)
			}
		}
		var err error
		if a.scope, err = compileScope(a.Scope); err != nil {
			failf("invalid_pattern", ".scope", "%v", err)
		}
	}
}

// bundleGrant is a grant of a bundle and the capabilities it gives here.
type bundleGrant struct {
	grant *policyv1.Grant
	caps  []string
	scope scopeMatcher
}

type bundle struct {
	// privileged is set if the bundle names a privileged capability of Combine,
	// even in a grant that is refused, or
	// Hive says that it gives one in any service.
	privileged bool
	// admin is set if the bundle names one of adminCapabilities, likewise.
	admin  bool
	grants []bundleGrant
}

// Bundles is the synced copy of Hive's bundles and central assignments. Its age
// counts at every evaluation. A nil *Bundles grants nothing.
type Bundles struct {
	enabled bool
	cache   domain.PolicyBundles

	version  string
	maxAge   time.Duration
	bundles  map[string]*bundle
	central  []BundleAssignment
	problems []string
}

// ParseBundles validates a ListBundlesResponse. It refuses one that is malformed
// as a whole. Single entries that Combine must not apply are left out and
// described by Problems.
func ParseBundles(data []byte) (*Bundles, error) {
	var doc policyv1.ListBundlesResponse
	if err := wire.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("malformed bundles: %w", err)
	}
	b := &Bundles{version: doc.GetVersion(), maxAge: doc.GetMaxAge().AsDuration(), bundles: map[string]*bundle{}}
	if b.version == "" {
		return nil, errors.New("malformed bundles: missing version")
	}
	if doc.GetMaxAge().CheckValid() != nil || b.maxAge <= 0 {
		return nil, errors.New("malformed bundles: missing or invalid max_age")
	}
	for i, d := range doc.GetBundles() {
		if d.GetName() == "" || b.bundles[d.GetName()] != nil {
			return nil, fmt.Errorf("malformed bundles: bundles[%d]: missing or duplicate name %q", i, d.GetName())
		}
		b.bundles[d.GetName()] = b.compile(d)
	}
	ids := map[string]bool{}
	for i, a := range doc.GetAssignments() {
		if a.GetId() == "" || ids[a.GetId()] {
			return nil, fmt.Errorf("malformed bundles: assignments[%d]: missing or duplicate id %q", i, a.GetId())
		}
		ids[a.GetId()] = true
		b.addCentral(a)
	}
	return b, nil
}

func (b *Bundles) problemf(format string, args ...any) {
	b.problems = append(b.problems, fmt.Sprintf(format, args...))
}

func (b *Bundles) compile(d *policyv1.Bundle) *bundle {
	out := &bundle{privileged: d.GetPrivileged()}
	for _, g := range d.GetGrants() {
		caps, err := bundleCapabilities(g.GetPermission())
		if err != nil {
			b.problemf("bundle %q: refused grant %q: %v", d.GetName(), g.GetPermission(), err)
			continue
		}
		if len(caps) == 0 {
			continue // for other services
		}
		if slices.ContainsFunc(caps, func(c string) bool { return slices.Contains(adminCapabilities, c) }) {
			out.admin = true
		}
		if slices.ContainsFunc(caps, isPrivilegedCapability) {
			out.privileged = true
			// Only a grant that names its permission gets here, so caps has one.
			if len(g.GetScope()) > 0 {
				b.problemf("bundle %q: refused grant %q: a privileged permission must not have a scope in a bundle", d.GetName(), g.GetPermission())
				continue
			}
		}
		scope, err := compileScope(g.GetScope())
		if err != nil {
			b.problemf("bundle %q: refused grant %q: %v", d.GetName(), g.GetPermission(), err)
			continue
		}
		out.grants = append(out.grants, bundleGrant{grant: g, caps: caps, scope: scope})
	}
	return out
}

func (b *Bundles) addCentral(a *policyv1.BundleAssignment) {
	if b.bundles[a.GetBundle()] == nil {
		b.problemf("central assignment %q: unknown bundle %q", a.GetId(), a.GetBundle())
		return
	}
	scope, err := compileScope(a.GetScope())
	if err != nil {
		b.problemf("central assignment %q: refused: %v", a.GetId(), err)
		return
	}
	out := BundleAssignment{ID: a.GetId(), Bundle: a.GetBundle(), Scope: a.GetScope(), Description: a.GetDescription(), scope: scope}
	for _, pr := range a.GetPrincipals() {
		// Hive expands roles, and groups are each service's own: neither may
		// match something here that happens to have the same name.
		if s := strings.TrimSpace(pr); s == "" || strings.HasPrefix(s, rolePrefix) || strings.HasPrefix(s, groupPrefix) {
			b.problemf("central assignment %q: principal %q matches nobody", a.GetId(), pr)
			continue
		}
		out.Principals = append(out.Principals, pr)
	}
	b.central = append(b.central, out)
}

// isPrivilegedCapability reports whether bundles may give capability only
// without a scope and only while their copy is fresh.
func isPrivilegedCapability(capability string) bool {
	return sharedCapabilityOf(capability).privileged || isPrivileged([]string{capability})
}

// bundleCapabilities returns the capabilities that a permission in a bundle
// gives here, none if it is for another service. The error says why a permission
// must not be in a bundle.
func bundleCapabilities(permission string) ([]string, error) {
	parts := strings.Split(permission, ":")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return nil, errors.New("not a <service>:<resource>:<action> name")
	}
	service, resource, action := parts[0], parts[1], parts[2]
	for _, p := range []string{service, resource} {
		if p != "*" && hasWildcard(p) {
			return nil, errors.New("\"*\" must stand for a whole part")
		}
	}
	if hasWildcard(action) {
		return nil, errors.New("the action must not be a wildcard")
	}
	if service != "*" && service != sharedService {
		return nil, nil
	}
	if resource != "*" {
		capability := resource + ":" + action
		if explicitOnly(capability) {
			return nil, errors.New("only a rule in Combine's own policy can give this permission")
		}
		if _, known := KnownCapabilities[capability]; !known {
			if service == "*" {
				return nil, nil
			}
			return nil, errors.New("unknown permission")
		}
		return []string{capability}, nil
	}
	var caps []string
	for _, c := range sharedCapabilities {
		if strings.HasSuffix(c.capability, ":"+action) && !isPrivilegedCapability(c.capability) && !explicitOnly(c.capability) {
			caps = append(caps, c.capability)
		}
	}
	return caps, nil
}

// LoadBundles reads the synced bundles from the database. prev, which may be
// nil, saves parsing them again if they have not changed. An unreadable copy
// counts as never fetched until the next sync replaces it.
func LoadBundles(ctx context.Context, store domain.PolicyBundleStore, enabled bool, prev *Bundles) (*Bundles, error) {
	cache, err := store.GetPolicyBundles(ctx)
	if err != nil {
		return nil, err
	}
	return NewBundles(enabled, *cache, prev), nil
}

// NewBundles is LoadBundles for a copy that is already read.
func NewBundles(enabled bool, cache domain.PolicyBundles, prev *Bundles) *Bundles {
	b := &Bundles{}
	switch {
	case cache.CheckedAt.IsZero():
	case prev != nil && prev.cache.Data == cache.Data:
		cp := *prev
		b = &cp
	default:
		parsed, err := ParseBundles([]byte(cache.Data))
		if err != nil {
			log.Error("ignoring permission bundles until the next Hive sync", "err", err)
			break
		}
		b = parsed
	}
	b.enabled, b.cache = enabled, cache
	return b
}

// BundleState says which grants from bundles are in force.
type BundleState string

// Bundle states.
const (
	BundlesOff          BundleState = "not_configured"
	BundlesNeverFetched BundleState = "never_fetched"
	BundlesActive       BundleState = "active"
	// BundlesStale means that privileged grants from bundles have stopped.
	// Ordinary ones keep working.
	BundlesStale BundleState = "stale"
)

// State reports which grants from bundles are in force now.
func (b *Bundles) State() BundleState {
	switch {
	case b == nil || !b.enabled:
		return BundlesOff
	case b.version == "":
		return BundlesNeverFetched
	}
	if age := b.Age(); age >= b.maxAge || age < -maxClockSkew {
		return BundlesStale
	}
	return BundlesActive
}

func (b *Bundles) inForce() bool {
	s := b.State()
	return s == BundlesActive || s == BundlesStale
}

// Age is the time since Hive last confirmed the copy. It means nothing before
// the first fetch.
func (b *Bundles) Age() time.Duration { return time.Since(b.cache.CheckedAt) }

// MaxAge is how long privileged grants outlive the last successful fetch.
func (b *Bundles) MaxAge() time.Duration { return b.maxAge }

// Version identifies the bundles and central assignments in force, or is empty
// if there are none. Whatever is derived from an evaluation, such as a page
// token, is valid only for one version.
func (b *Bundles) Version() string {
	if !b.inForce() {
		return ""
	}
	return b.version
}

// ID is the version that Hive gave the bundles, whether or not they are in force.
func (b *Bundles) ID() string { return b.version }

// Problems describes the entries that Combine refuses to apply.
func (b *Bundles) Problems() []string { return b.problems }

// isPrivileged reports whether the named bundle may give a privileged
// permission. One that Combine does not know might.
func (b *Bundles) isPrivileged(name string) bool {
	if b == nil || b.bundles[name] == nil {
		return true
	}
	return b.bundles[name].privileged
}

// isAdmin reports whether a bundle makes its holders admins, as an unknown one
// may.
func (b *Bundles) isAdmin(name string) bool {
	return b == nil || b.bundles[name] == nil || b.bundles[name].admin
}

// WithBundles returns a copy of p that also grants what b gives.
func (p *Policy) WithBundles(b *Bundles) *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.bundles = b
	return &cp
}

// centralAssignments returns Hive's assignments if they are in force.
func (p *Policy) centralAssignments() []BundleAssignment {
	if !p.bundles.inForce() {
		return nil
	}
	return p.bundles.central
}

// BundleDecision is what bundles say about one check.
type BundleDecision struct {
	// Sources are the grants that allow it. Any one is enough.
	Sources []*policyv1.GrantSource
	// Stale is set if only a privileged grant would allow it, but the copy of the
	// bundles is too old ("bundles_stale").
	Stale bool
	// Unknown is set if a grant for Leads might allow it, but Hive can't say who
	// is one.
	Unknown bool
}

// BundleGrants returns every grant from a bundle that lets c exercise capability
// on repo (and optional branch). Can uses the same decision. Token scopes are
// ignored, as in Can.
func (p *Policy) BundleGrants(c Caller, capability, repo, branch string) BundleDecision {
	if p == nil {
		return BundleDecision{}
	}
	c = p.settle(c)
	return p.bundleGrants(c, p.groupSet(c), capability, target{repo: repo, branch: branch}, false)
}

// bundleGrants is BundleGrants for a settled caller and its groups. With first
// set, it stops at the first source.
func (p *Policy) bundleGrants(c Caller, groups map[string]struct{}, capability string, t target, first bool) (d BundleDecision) {
	// Grants for Leads come last, because they have to ask Hive.
	hits := slices.Collect(p.bundleHits(capability, t))
	slices.SortStableFunc(hits, func(a, b hit) int {
		switch {
		case a.lead == b.lead:
			return 0
		case a.lead:
			return 1
		}
		return -1
	})
	for _, h := range hits {
		matched := p.matchingPrincipal(h.principals, c, groups)
		if matched == "" {
			continue
		}
		switch covers := p.covers(h, c); {
		case covers == no:
		case covers == unknown:
			d.Unknown = true
		case h.stale:
			d.Stale = len(d.Sources) == 0
		default:
			d.Stale = false
			d.Sources = append(d.Sources, h.source(matched))
			if first {
				return d
			}
		}
	}
	return d
}

// bundleHits yields every grant from an assigned bundle that gives capability
// on t to the principals of the assignment. An unscoped grant of CapPolicyAdmin
// gives every capability, but only while the bundles are fresh.
func (p *Policy) bundleHits(capability string, t target) iter.Seq[hit] {
	return func(yield func(hit) bool) {
		if !p.bundles.inForce() || explicitOnly(capability) {
			return
		}
		privileged := isPrivilegedCapability(capability)
		old := p.bundles.State() != BundlesActive
		keys := sharedCapabilityOf(capability).scopeKeys
		t := p.withDefaultBranch(t)
		t.assumeOwn = true

		visit := func(a *BundleAssignment, name string) bool {
			def := p.bundles.bundles[a.Bundle]
			if def == nil || privileged && len(a.scope) > 0 || !a.scope.matches(keys, t) {
				return true
			}
			for _, g := range def.grants {
				everything := len(a.scope) == 0 && len(g.scope) == 0 && slices.Contains(g.caps, CapPolicyAdmin)
				if !everything && !slices.Contains(g.caps, capability) || !g.scope.matches(keys, t) {
					continue
				}
				if t.mode == modeAnywhere && !satisfiable(a.scope, g.scope) {
					continue
				}
				source := func(matched string) *policyv1.GrantSource {
					return &policyv1.GrantSource{
						Kind: "bundle", Bundle: a.Bundle, BundleAssignment: name,
						MatchedPrincipal: matched, Grant: g.grant, AssignmentScope: a.Scope,
					}
				}
				if !yield(hit{
					principals: a.Principals, source: source, stale: old && (privileged || everything),
					own: !everything && ownOnly(capability, a.Scope, g.grant.GetScope()), lead: leadOnly(a.Scope, g.grant.GetScope()), capability: capability, target: t,
				}) {
					return false
				}
			}
			return true
		}
		for i := range p.BundleAssignments {
			a := &p.BundleAssignments[i]
			name := a.ID
			if name == "" {
				name = fmt.Sprintf("bundle_assignments[%d]", i)
			}
			if !visit(a, name) {
				return
			}
		}
		for i := range p.bundles.central {
			a := &p.bundles.central[i]
			if !visit(a, centralPrefix+a.ID) {
				return
			}
		}
	}
}

// privilegedAssignments returns the assignments, central ones included, of
// bundles that may give a privileged permission, whether or not they are fresh.
func (p *Policy) privilegedAssignments() []BundleAssignment {
	var out []BundleAssignment
	for _, a := range slices.Concat(p.BundleAssignments, p.centralAssignments()) {
		if p.bundles.isPrivileged(a.Bundle) {
			out = append(out, a)
		}
	}
	return out
}

// BundleWarnings lists the reasons why the bundle assignments of p may grant
// nothing.
func (p *Policy) BundleWarnings() []string {
	if p == nil || len(p.BundleAssignments) == 0 {
		return nil
	}
	switch p.bundles.State() {
	case BundlesOff:
		return []string{"bundle assignments grant nothing: Hive is not configured"}
	case BundlesNeverFetched:
		return []string{"bundle assignments grant nothing: bundles have never been fetched from Hive"}
	}
	var out []string
	if p.bundles.State() == BundlesStale {
		out = append(out, fmt.Sprintf("privileged grants from bundles have stopped: the last successful fetch from Hive was at %s, over %s ago",
			p.bundles.cache.CheckedAt.UTC().Format(time.RFC3339), p.bundles.maxAge))
	}
	for i, a := range p.BundleAssignments {
		if p.bundles.bundles[a.Bundle] == nil {
			out = append(out, fmt.Sprintf("bundle_assignments[%d]: bundle %q does not exist in Hive and grants nothing", i, a.Bundle))
		} else if len(a.Scope) > 0 && p.bundles.isPrivileged(a.Bundle) {
			out = append(out, fmt.Sprintf("bundle_assignments[%d]: the privileged permissions of bundle %q are not granted: the assignment has a scope", i, a.Bundle))
		}
	}
	return out
}

// CheckBundles verifies the bundle assignments that proposed adds to old. Those
// already in old are left alone, so that deleting a bundle in Hive never blocks
// other edits. Every error wraps ErrInvalidBundles.
func CheckBundles(b *Bundles, old, proposed *Policy) error {
	for _, a := range proposed.BundleAssignments {
		if slices.ContainsFunc(old.BundleAssignments, a.equal) {
			continue
		}
		if err := b.checkAssignment(a); err != nil {
			return err
		}
	}
	return nil
}

func (b *Bundles) checkAssignment(a BundleAssignment) error {
	switch st := b.State(); {
	case st == BundlesOff:
		return fmt.Errorf("%w: cannot assign bundle %q: Hive is not configured (see --hive-url)", ErrInvalidBundles, a.Bundle)
	case st == BundlesNeverFetched:
		return fmt.Errorf("%w: cannot assign bundle %q: bundles have never been fetched from Hive", ErrInvalidBundles, a.Bundle)
	case b.bundles[a.Bundle] == nil:
		return fmt.Errorf("%w: bundle %q does not exist in Hive", ErrInvalidBundles, a.Bundle)
	case len(a.Scope) > 0 && b.isPrivileged(a.Bundle):
		return fmt.Errorf("%w: bundle %q is privileged, so its assignment must not have a scope", ErrScopedBundle, a.Bundle)
	}
	return nil
}
