// Package policy parses, validates, hot-reloads, and evaluates HuJSON
// authorization policy files for Combine.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/google/uuid"
	"github.com/tailscale/hujson"
)

// KnownCapabilities lists all valid capability strings (excluding "*").
var KnownCapabilities = map[string]struct{}{
	"repo:read":           {},
	"repo:write":          {},
	"repo:admin":          {},
	CapRepoCreate:         {},
	CapRepoForgeAdmin:     {},
	CapBundleUpload:       {},
	CapBundleRead:         {},
	CapBundlePromote:      {},
	CapBuildReceiptVerify: {},

	CapTransferOffer:   {},
	CapTransferFetch:   {},
	CapTransferImport:  {},
	CapTransferPromote: {},

	"pr:read":        {},
	"pr:write":       {},
	"pr:merge":       {},
	"issue:read":     {},
	"issue:write":    {},
	"webhook:admin":  {},
	"key:manage":     {},
	CapPolicyRead:    {},
	CapPolicyOnboard: {},
	CapPolicyAdmin:   {},

	CapAgentKeyManage: {},
	CapActForUser:     {},

	CapBundleUploadForOwner: {},

	CapDelegateRepoPreview: {},
	CapDelegateRepoCreate:  {},

	CapDelegateWebhookCreate:            {},
	CapDelegateRepoConditionalDelete:    {},
	CapDelegateWebhookConditionalDelete: {},
	CapDelegateImportStart:              {},
	CapDelegateImportStatus:             {},
	CapDelegateImportCancel:             {},
	CapDelegateImportResume:             {},
	CapDelegateWorkflowPublish:          {},
	CapDelegateWorkflowOpenPR:           {},
	CapDelegateWorkflowUpdatePR:         {},
	CapDelegateWorkflowMerge:            {},
	CapDelegateWorkflowStatus:           {},
	CapDelegateWorkflowRevoke:           {},
}

// Capabilities over the authorization policy itself, over agents' API keys and
// to act for someone else. They are global, so only rules with repo "*" and no branch restriction can
// grant them.
const (
	CapPolicyRead    = "policy:read"
	CapPolicyOnboard = "policy:onboard"
	// CapPolicyAdmin includes every capability that is not explicitOnly, also those
	// that are added later. Only changing super admins takes more.
	CapPolicyAdmin = "policy:admin"
	// CapAgentKeyManage covers the API keys of agents without those rights.
	CapAgentKeyManage = "agent-key:manage"

	// CapActForUser lets a service act on behalf of a user it names, such as
	// reading a web bundle for them.
	// It is for Pylon alone, so only a rule that names it grants it: "*" does
	// not, and neither does being a super admin or bootstrap admin.
	CapActForUser = "bundle:act-for-user"

	// CapBundleUploadForOwner lets a service name the owner that it uploads a web
	// bundle for, who must hold CapBundleUpload. It allows no upload by itself.
	// Like CapActForUser, only a rule that names it grants it.
	CapBundleUploadForOwner = "bundle:upload-for-owner"

	policyCapPrefix = "policy:"
)

// CapRepoForgeAdmin manages a repository's desired settings on its upstream
// forge (GitHub). It is admin-only by default: a "*" capability grants it only
// in a rule for every repository and branch, so per-repository grants, such as
// those of Leads, must name it.
const CapRepoForgeAdmin = "repo:forge_admin"

// CapBundleUpload uploads web bundles and gets receipts for them, which vouch
// for the job and commit of a build. It is for the trusted service that collects
// builds, so like repo:forge_admin it must be named outside rules for everything.
// Its target is BundleTarget, not a repository.
const CapBundleUpload = "bundle:upload"

// CapBundleRead reads the files and manifests of web bundles for users who may
// open the app, which is checked separately. It is for the service that serves
// the apps, Pylon, and works like CapBundleUpload. Neither includes the other.
const CapBundleRead = "bundle:read"

// CapBundlePromote decides which build of an app is live on a channel, rollbacks
// included. It is for the service that approves releases, and works like
// CapBundleUpload. Neither includes the other.
const CapBundlePromote = "bundle:promote"

// CapBuildReceiptVerify asks Combine to verify a build of a repository and write a receipt
// for its container image. It neither includes repo:read nor is included in it, and like
// repo:forge_admin it must be named outside rules for everything.
const CapBuildReceiptVerify = "build_receipt:verify"

// Capabilities to exchange exact revisions with another Fort. Only a rule that names one
// grants it: "*" does not, and neither does being a super admin or bootstrap admin. None
// includes another one, or any right on repositories.
const (
	// CapTransferOffer makes, reads and revokes offers of a repository.
	CapTransferOffer = "revision_transfer:offer"
	// CapTransferFetch reads the offers made to the caller. It is not about a
	// repository, so only rules for every repository can grant it.
	CapTransferFetch = "revision_transfer:fetch"
	// CapTransferImport imports into the quarantine of a repository.
	CapTransferImport = "revision_transfer:import"
	// CapTransferPromote makes an import visible on a new branch of a repository.
	CapTransferPromote = "revision_transfer:promote"
)

// repoTransfers are the transfer capabilities that rules can give for some repositories.
var repoTransfers = []string{CapTransferOffer, CapTransferImport, CapTransferPromote}

// BundleTarget is what the repo pattern of a rule matches for the web bundles of
// an app, such as "bundle:prj_1/*". Repository names have no colon.
func BundleTarget(projectID, appID string) string {
	return bundleTargetPrefix + projectID + "/" + appID
}

// namedCapabilities are those that "*" grants only in rules for every
// repository and branch.
var namedCapabilities = []string{CapRepoForgeAdmin, CapBundleUpload, CapBundleRead, CapBundlePromote, CapBuildReceiptVerify}

// Policy defines coarse group memberships and Combine capability rules loaded from HuJSON.
// Top-level keys owned by sibling services (such as "hive", "channels", "acls", "nexus") are ignored.
type Policy struct {
	Groups  map[string][]string `json:"groups"`
	Combine []Rule              `json:"combine"`
	// BundleAssignments give shared bundles from Hive to principals.
	BundleAssignments []BundleAssignment `json:"bundle_assignments,omitempty"`
	// Tests run before every save.
	Tests []AssertionTest `json:"tests,omitempty"`

	// source is the document that the policy was parsed from.
	source []byte
	// testIssues are the problems of Tests.
	testIssues issueList

	// bootstrap comes from static daemon configuration and is never part of the
	// stored document.
	bootstrap Bootstrap
	// teams is the synced copy of Hive's teams, also not part of the document.
	teams *Teams
	// bundles is the synced copy of Hive's permission bundles, likewise.
	bundles *Bundles
	// repos finds out what some rules depend on, likewise.
	repos *Repos
	// leads finds out who is a Lead now, likewise.
	leads *leadCheck
}

// Rule grants permissions to matching principals, in one of two forms: either
// capabilities on matching repositories (and optional branch globs), or Grants,
// each with its own scope.
type Rule struct {
	ID           string   `json:"id,omitempty"`
	Description  string   `json:"description,omitempty"`
	Repo         string   `json:"repo,omitempty"`
	Principals   []string `json:"principals"`
	Capabilities []string `json:"capabilities,omitempty"`
	Branches     []string `json:"branches,omitempty"`
	Grants       []Grant  `json:"grants,omitempty"`

	repoGlob    *pattern
	branchGlobs []*pattern
	// expanded is what Grants give, as rules of the other form. In these, grant is
	// the index in Grants that they come from.
	expanded []Rule
	grant    int
	// team is the ID of the team that an expanded rule is for, if its capability
	// is about one.
	team string
}

// Parse parses and validates a HuJSON or JSON policy document.
// Comments and trailing commas are stripped before strict decoding.
// Unknown top-level keys are ignored so a shared permissions.hujson can serve
// multiple WorkFort services; fields inside "groups", "combine" and
// "bundle_assignments" are strictly validated.
//
// Problems with the assertion tests do not fail it, so that they never disable a
// policy that is in force. CheckAssertions reports them.
func Parse(data []byte) (*Policy, error) {
	p, issues, err := parse(data)
	if err != nil {
		return nil, err
	}
	for _, issue := range issues {
		if issue.GetSeverity() == severityError {
			return nil, errors.New(issue.GetMessage())
		}
	}
	return p, nil
}

// parse is Parse, but it returns every problem of a document that it can decode,
// except those of the tests, which stay in the policy.
func parse(data []byte) (*Policy, []*policyv1.ValidationIssue, error) {
	// Standardize blanks the comments in its argument, too.
	std, err := hujson.Standardize(slices.Clone(data))
	if err != nil {
		return nil, nil, fmt.Errorf("standardize hujson: %w", err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(std, &top); err != nil {
		return nil, nil, fmt.Errorf("decode policy object: %w", err)
	}

	p := &Policy{
		Groups: make(map[string][]string),
		source: slices.Clone(data),
	}
	var issues issueList

	if rawGroups, ok := top["groups"]; ok && !isNullJSON(rawGroups) {
		if err := decodeStrict(rawGroups, &p.Groups); err != nil {
			return nil, nil, fmt.Errorf("decode groups: %w", err)
		}
		for g, gName := range slices.Sorted(maps.Keys(p.Groups)) {
			if strings.TrimSpace(gName) == "" {
				issues.failf("invalid_group", fmt.Sprintf("groups[%d].name", g), "groups: empty group name")
			}
			for i, m := range p.Groups[gName] {
				path := fmt.Sprintf("groups[%d].members[%d]", g, i)
				if strings.TrimSpace(m) == "" {
					issues.failf("empty_principals", path, "groups[%q][%d]: empty member", gName, i)
				}
				if gName == SuperAdminGroup && isTeamRef(m) {
					issues.failf("invalid_super_admins", path, "groups[%q][%d]: %v", gName, i, errTeamSuperAdmin)
				}
			}
		}
	}

	if rawCombine, ok := top["combine"]; ok && !isNullJSON(rawCombine) {
		if err := decodeStrict(rawCombine, &p.Combine); err != nil {
			return nil, nil, fmt.Errorf("decode combine rules: %w", err)
		}
	}
	ids := map[string]bool{}
	for i := range p.Combine {
		rule := &p.Combine[i]
		if id := rule.ID; id != "" {
			if strings.TrimSpace(id) != id || strings.HasPrefix(id, "rules[") {
				issues.failf("invalid_id", fmt.Sprintf("rules[%d].id", i), "combine[%d]: invalid id %q: it must not start with \"rules[\" or have spaces around it", i, id)
			}
			if ids[id] {
				issues.failf("duplicate_id", fmt.Sprintf("rules[%d].id", i), "combine[%d]: duplicate id %q", i, id)
			}
			ids[id] = true
		}
		rule.compile(i, &issues)
	}

	if raw, ok := top["bundle_assignments"]; ok && !isNullJSON(raw) {
		if err := decodeStrict(raw, &p.BundleAssignments); err != nil {
			return nil, nil, fmt.Errorf("decode bundle_assignments: %w", err)
		}
		parseAssignments(p.BundleAssignments, &issues)
	}

	if raw, ok := top["tests"]; ok && !isNullJSON(raw) {
		p.parseTests(raw)
	}
	return p, issues, nil
}

// compile validates rule i of a document and prepares it for evaluation.
func (r *Rule) compile(i int, issues *issueList) {
	at := fmt.Sprintf("rules[%d]", i)
	if err := checkPrincipals(r.Principals); err != nil {
		issues.failf("empty_principals", at+principalPath(err), "combine[%d]%v", i, err)
	}
	if len(r.Grants) > 0 {
		if r.Repo != "" || len(r.Capabilities) > 0 || len(r.Branches) > 0 {
			issues.failf("invalid_rule", at, "combine[%d]: a rule has either grants or repo, capabilities and branches", i)
			return
		}
		r.compileGrants(i, issues)
		return
	}

	if strings.TrimSpace(r.Repo) == "" {
		issues.failf("invalid_pattern", at, "combine[%d]: repo pattern is required", i)
		return
	}
	if r.Repo != "*" {
		g, err := compilePattern(r.Repo)
		if err != nil {
			issues.failf("invalid_pattern", at, "combine[%d]: invalid repo glob %q: %v", i, r.Repo, err)
			return
		}
		r.repoGlob = g
	}
	if slices.ContainsFunc(r.Capabilities, func(name string) bool { c, _ := capabilityNamed(name); return isDelegation(c) }) {
		issues.failf("privileged_scoped", at, "combine[%d]: delegate:* permissions need a rule with grants, each with the scope key %q", i, scopeTeam)
		return
	}
	if len(r.Capabilities) == 0 {
		issues.failf("empty_grants", at+".grants", "combine[%d]: capabilities must not be empty", i)
	}
	var aliases []string
	for j, name := range r.Capabilities {
		if name == "*" {
			continue
		}
		capability, ok := capabilityNamed(name)
		if !ok {
			issues.failf("unknown_permission", at+".grants", "combine[%d].capabilities[%d]: unknown capability %q", i, j, name)
			continue
		}
		if name == capability {
			aliases = append(aliases, name)
		}
		r.Capabilities[j] = capability
	}
	if len(aliases) > 0 {
		issues.warnf(codeAlias, at+".grants", "combine[%d]: older names of permissions, which now start with %q: %s", i, sharedService+":", strings.Join(aliases, ", "))
	}
	if (r.Repo != "*" || len(r.Branches) > 0) && slices.ContainsFunc(r.Capabilities, IsGlobalCapability) {
		issues.failf("privileged_scoped", at, "combine[%d]: policy:*, agent-key:manage, bundle:act-for-user, bundle:upload-for-owner and revision_transfer:fetch capabilities require repo \"*\" and no branches", i)
	}
	for j, br := range r.Branches {
		if strings.TrimSpace(br) == "" {
			issues.failf("invalid_pattern", at, "combine[%d].branches[%d]: branch pattern must not be empty", i, j)
			continue
		}
		bg, err := compilePattern(br)
		if err != nil {
			issues.failf("invalid_pattern", at, "combine[%d].branches[%d]: invalid branch glob %q: %v", i, j, br, err)
			continue
		}
		r.branchGlobs = append(r.branchGlobs, bg)
	}
}

// principalPath returns the path that an error of checkPrincipals starts with.
func principalPath(err error) string {
	if path, _, _ := strings.Cut(err.Error(), ":"); path != "" {
		return path
	}
	return ".principals"
}

// checkPrincipals validates the principals of a rule or bundle assignment. Its
// errors continue the path of what they belong to.
func checkPrincipals(principals []string) error {
	if len(principals) == 0 {
		return errors.New(": principals must not be empty")
	}
	for j, pr := range principals {
		pr = strings.TrimSpace(pr)
		if pr == "" {
			return fmt.Errorf(".principals[%d]: principal must not be empty", j)
		}
		if strings.HasPrefix(pr, "group:") && strings.TrimSpace(strings.TrimPrefix(pr, "group:")) == "" {
			return fmt.Errorf(".principals[%d]: group name must not be empty", j)
		}
		if slug, ok := teamSlug(pr); ok && slug == "" {
			return fmt.Errorf(".principals[%d]: team slug must not be empty", j)
		}
	}
	return nil
}

func isNullJSON(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func decodeStrict(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}

// settle drops the username of c if it evidently belongs to someone else: it has
// the form of a subject, or Hive knows an agent or user with that ID. This
// catches names that no stored identity has yet.
func (p *Policy) settle(c Caller) Caller {
	if !c.NameVouched && c.Username != c.Subject && (looksLikeSubject(c.Username) || p.teams.hasMember(c.Username)) {
		c.Username = ""
	}
	return c
}

// looksLikeSubject reports whether name is a UUID, as the subjects of people
// are, or the subject of a Pocket ID client.
func looksLikeSubject(name string) bool {
	return uuid.Validate(strings.TrimPrefix(name, "client-")) == nil
}

// Mentions reports whether p names name anywhere, exactly or by wildcard.
func (p *Policy) Mentions(name string) bool {
	if p == nil {
		return false
	}
	names := func(entry string) bool { return entry == name || wildcardMatches(entry, name) }
	if slices.ContainsFunc(slices.Concat(p.bootstrap.Admins, p.bootstrap.SuperAdmins, p.principals()), names) {
		return true
	}
	for _, a := range p.centralAssignments() {
		if slices.ContainsFunc(a.Principals, names) {
			return true
		}
	}
	for _, members := range p.Groups {
		if slices.ContainsFunc(members, names) {
			return true
		}
	}
	return false
}

// EffectiveGroups returns the deduplicated, sorted union of the token groups of
// c and any policy groups that list c as a member, by name or wildcard.
// Names that look like a team ("team:...") are dropped: only Hive says who is in
// a team.
func (p *Policy) EffectiveGroups(c Caller) []string {
	set := make(map[string]struct{}, len(c.Groups))
	for _, g := range c.Groups {
		if g = strings.TrimSpace(g); g != "" && !isTeamRef(g) {
			set[g] = struct{}{}
		}
	}
	if p != nil {
		c = p.settle(c)
		for groupName, members := range p.Groups {
			if isTeamRef(groupName) {
				continue
			}
			if groupLists(groupName, members, c) {
				set[groupName] = struct{}{}
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for g := range set {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// groupSet is EffectiveGroups as a set.
func (p *Policy) groupSet(c Caller) map[string]struct{} {
	groups := p.EffectiveGroups(c)
	set := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		set[g] = struct{}{}
	}
	return set
}

// Can reports whether a bootstrap admin entry, a rule or a bundle allows c to
// exercise capability on repo (and optional branch). It ignores super admins and
// token scopes: use Allows to authorize a call. Default is deny if policy is nil
// or nothing matches.
func (p *Policy) Can(c Caller, capability, repo, branch string) bool {
	return p.can(c, capability, target{repo: repo, branch: branch}) == yes
}

func (p *Policy) can(c Caller, capability string, t target) answer {
	if p == nil {
		return no
	}
	if _, valid := KnownCapabilities[capability]; !valid {
		return no
	}

	c = p.settle(c)
	if !explicitOnly(capability) && p.IsBootstrap(c) {
		return yes
	}
	// This comes before the checks of the target: an admin need not be in the team
	// that a repository is created for.
	if !explicitOnly(capability) && capability != CapPolicyAdmin && p.can(c, CapPolicyAdmin, target{}) == yes {
		return yes
	}

	t = p.forCaller(c, capability, t)
	if capability == CapRepoCreate && !t.isOwn() {
		return no
	}

	// Rules for Leads come last, because they have to ask Hive.
	t.assumeLead = true
	groupSet, forLeads := p.groupSet(c), false
	for rule := range p.plainRules() {
		if rule.gives(capability, t) && p.matchesPrincipal(rule.Principals, c, groupSet) {
			if rule.Repo != scopeLead {
				return yes
			}
			forLeads = true
		}
	}
	bundles := p.bundleGrants(c, groupSet, capability, t, true)
	switch {
	case len(bundles.Sources) > 0:
		return yes
	case forLeads:
		return p.isLead(c, capability, t)
	case bundles.Unknown:
		return unknown
	}
	return no
}

// WithBootstrap returns a copy of p that honors the bootstrap principals b.
func (p *Policy) WithBootstrap(b Bootstrap) *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.bootstrap = b
	return &cp
}

// WithoutBootstrapAdmins returns a copy of p in which only rules and super
// admins grant capabilities: the deprecated bootstrap admins count for nothing.
func (p *Policy) WithoutBootstrapAdmins() *Policy {
	if p == nil {
		return nil
	}
	cp := *p
	cp.bootstrap.Admins = nil
	return &cp
}

// IsBootstrap reports whether c is a bootstrap admin.
func (p *Policy) IsBootstrap(c Caller) bool {
	if p == nil {
		return false
	}
	return p.settle(c).isAny(p.bootstrap.Admins)
}

// IsGlobalCapability reports whether capability is one that only rules for
// every repository can grant: policy:*, agent-key:manage,
// bundle:act-for-user, bundle:upload-for-owner, revision_transfer:fetch or delegate:*.
func IsGlobalCapability(capability string) bool {
	return strings.HasPrefix(capability, policyCapPrefix) || capability == CapAgentKeyManage ||
		explicitOnly(capability) && !slices.Contains(repoTransfers, capability)
}

// IsExplicitCapability reports whether capability is never part of "everything": somebody
// must decide to name it in a rule.
func IsExplicitCapability(capability string) bool { return explicitOnly(capability) }

// explicitOnly reports whether only a rule that names capability grants it: "*"
// does not, and neither does being a super admin or bootstrap admin.
func explicitOnly(capability string) bool {
	return capability == CapActForUser || capability == CapBundleUploadForOwner || isDelegation(capability) ||
		capability == CapTransferFetch || slices.Contains(repoTransfers, capability)
}

// ScopesExceed reports whether a credential with the wanted scopes could use a
// global capability that one with the held scopes cannot. No scopes means no
// limit.
func ScopesExceed(held, wanted []string) bool {
	for c := range KnownCapabilities {
		if IsGlobalCapability(c) && ScopeAllows(wanted, c) && !ScopeAllows(held, c) {
			return true
		}
	}
	return false
}

// ScopeAllows reports whether token scopes permit capability (empty scopes allow all).
func ScopeAllows(scopes []string, capability string) bool {
	if len(scopes) == 0 {
		return true
	}
	return matchCapability(scopes, capability)
}

// gives reports whether r lets its principals exercise capability on t.
func (r *Rule) gives(capability string, t target) bool {
	if IsGlobalCapability(capability) && (r.Repo != "*" || len(r.Branches) > 0) {
		return false
	}
	if isDelegation(capability) && (r.team == "" || r.team != t.team) {
		return false
	}
	return matchRepo(r, t) && matchBranch(r, t) && ruleGrants(r, capability)
}

func matchRepo(rule *Rule, t target) bool {
	if rule.Repo == "*" {
		return true
	}
	if t.repo == "" || rule.repoGlob == nil {
		return false
	}
	return rule.repoGlob.onRepo(t)
}

func matchBranch(rule *Rule, t target) bool {
	if len(rule.branchGlobs) == 0 {
		return true
	}
	if t.mode == modeOutsideBranches {
		return slices.ContainsFunc(rule.branchGlobs, (*pattern).everything)
	}
	if t.branch == "" {
		return true
	}
	for _, bg := range rule.branchGlobs {
		if bg.onBranch(t) {
			return true
		}
	}
	return false
}

// ruleGrants reports whether rule names capability. "*" stands for one of
// namedCapabilities only in rules for every repository and branch, and never for
// capabilities that are explicitOnly. CapPolicyAdmin stands for the same as "*" in
// such a rule.
func ruleGrants(rule *Rule, capability string) bool {
	if explicitOnly(capability) {
		return slices.Contains(rule.Capabilities, capability)
	}
	if rule.Repo == "*" && len(rule.Branches) == 0 && slices.Contains(rule.Capabilities, CapPolicyAdmin) {
		return true
	}
	if slices.Contains(namedCapabilities, capability) && (rule.Repo != "*" || len(rule.Branches) > 0) {
		return slices.Contains(rule.Capabilities, capability)
	}
	return matchCapability(rule.Capabilities, capability)
}

func matchCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == "*" || c == want {
			return true
		}
	}
	return false
}

func (p *Policy) matchesPrincipal(principals []string, c Caller, groupSet map[string]struct{}) bool {
	return p.matchingPrincipal(principals, c, groupSet) != ""
}

// matchingPrincipal returns the first of principals that covers c, or "".
func (p *Policy) matchingPrincipal(principals []string, c Caller, groupSet map[string]struct{}) string {
	for _, entry := range principals {
		if entry == "*" {
			if c.exact {
				continue
			}
			return entry
		}
		if slug, ok := teamSlug(entry); ok {
			if !hasWildcard(slug) && p.teams.grants(slug, c.Principal) {
				return entry
			}
			continue
		}
		if g, ok := strings.CutPrefix(entry, groupPrefix); ok {
			if _, in := groupSet[g]; in && !hasWildcard(g) {
				return entry
			}
			continue
		}
		if c.matches(entry) {
			return entry
		}
	}
	return ""
}
