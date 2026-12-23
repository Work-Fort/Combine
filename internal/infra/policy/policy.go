// Package policy parses, validates, hot-reloads, and evaluates HuJSON
// authorization policy files for Combine.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/gobwas/glob"
	"github.com/google/uuid"
	"github.com/tailscale/hujson"
)

// KnownCapabilities lists all valid capability strings (excluding "*").
var KnownCapabilities = map[string]struct{}{
	"repo:read":       {},
	"repo:write":      {},
	"repo:admin":      {},
	CapRepoForgeAdmin: {},
	CapBundleUpload:   {},
	CapBundleRead:     {},
	CapBundlePromote:  {},
	"pr:read":         {},
	"pr:write":        {},
	"pr:merge":        {},
	"issue:read":      {},
	"issue:write":     {},
	"webhook:admin":   {},
	"key:manage":      {},
	CapPolicyRead:     {},
	CapPolicyOnboard:  {},
	CapPolicyAdmin:    {},

	CapAgentKeyManage: {},
	CapActForUser:     {},

	CapBundleUploadForOwner: {},
}

// Capabilities over the authorization policy itself, over agents' API keys and
// to act for someone else. They are global, so only rules with repo "*" and no branch restriction can
// grant them.
const (
	CapPolicyRead    = "policy:read"
	CapPolicyOnboard = "policy:onboard"
	CapPolicyAdmin   = "policy:admin"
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

// BundleTarget is what the repo pattern of a rule matches for the web bundles of
// an app, such as "bundle:prj_1/*". Repository names have no colon.
func BundleTarget(projectID, appID string) string {
	return bundleTargetPrefix + projectID + "/" + appID
}

// namedCapabilities are those that "*" grants only in rules for every
// repository and branch.
var namedCapabilities = []string{CapRepoForgeAdmin, CapBundleUpload, CapBundleRead, CapBundlePromote}

// Policy defines coarse group memberships and Combine capability rules loaded from HuJSON.
// Top-level keys owned by sibling services (such as "hive", "channels", "acls", "nexus") are ignored.
type Policy struct {
	Groups  map[string][]string `json:"groups"`
	Combine []Rule              `json:"combine"`
	// BundleAssignments give shared bundles from Hive to principals.
	BundleAssignments []BundleAssignment `json:"bundle_assignments,omitempty"`

	// bootstrap comes from static daemon configuration and is never part of the
	// stored document.
	bootstrap Bootstrap
	// teams is the synced copy of Hive's teams, also not part of the document.
	teams *Teams
	// bundles is the synced copy of Hive's permission bundles, likewise.
	bundles *Bundles
}

// Rule grants capabilities on matching repositories (and optional branch globs)
// to matching principals.
type Rule struct {
	Repo         string   `json:"repo"`
	Principals   []string `json:"principals"`
	Capabilities []string `json:"capabilities"`
	Branches     []string `json:"branches,omitempty"`

	repoGlob    glob.Glob
	branchGlobs []glob.Glob
}

// Parse parses and validates a HuJSON or JSON policy document.
// Comments and trailing commas are stripped before strict decoding.
// Unknown top-level keys are ignored so a shared permissions.hujson can serve
// multiple WorkFort services; fields inside "groups", "combine" and
// "bundle_assignments" are strictly validated.
func Parse(data []byte) (*Policy, error) {
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil, fmt.Errorf("standardize hujson: %w", err)
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(std, &top); err != nil {
		return nil, fmt.Errorf("decode policy object: %w", err)
	}

	p := &Policy{
		Groups: make(map[string][]string),
	}

	if rawGroups, ok := top["groups"]; ok && !isNullJSON(rawGroups) {
		if err := decodeStrict(rawGroups, &p.Groups); err != nil {
			return nil, fmt.Errorf("decode groups: %w", err)
		}
		for gName, members := range p.Groups {
			if strings.TrimSpace(gName) == "" {
				return nil, fmt.Errorf("groups: empty group name")
			}
			for i, m := range members {
				if strings.TrimSpace(m) == "" {
					return nil, fmt.Errorf("groups[%q][%d]: empty member", gName, i)
				}
				if gName == SuperAdminGroup && isTeamRef(m) {
					return nil, fmt.Errorf("groups[%q][%d]: %w", gName, i, errTeamSuperAdmin)
				}
			}
		}
	}

	if rawCombine, ok := top["combine"]; ok && !isNullJSON(rawCombine) {
		if err := decodeStrict(rawCombine, &p.Combine); err != nil {
			return nil, fmt.Errorf("decode combine rules: %w", err)
		}
	}

	for i := range p.Combine {
		rule := &p.Combine[i]
		if strings.TrimSpace(rule.Repo) == "" {
			return nil, fmt.Errorf("combine[%d]: repo pattern is required", i)
		}
		if rule.Repo != "*" {
			g, err := glob.Compile(rule.Repo)
			if err != nil {
				return nil, fmt.Errorf("combine[%d]: invalid repo glob %q: %w", i, rule.Repo, err)
			}
			rule.repoGlob = g
		}
		if err := checkPrincipals(rule.Principals); err != nil {
			return nil, fmt.Errorf("combine[%d]%w", i, err)
		}
		if len(rule.Capabilities) == 0 {
			return nil, fmt.Errorf("combine[%d]: capabilities must not be empty", i)
		}
		for j, capName := range rule.Capabilities {
			if capName == "*" {
				continue
			}
			if _, ok := KnownCapabilities[capName]; !ok {
				return nil, fmt.Errorf("combine[%d].capabilities[%d]: unknown capability %q", i, j, capName)
			}
		}
		if (rule.Repo != "*" || len(rule.Branches) > 0) && slices.ContainsFunc(rule.Capabilities, IsGlobalCapability) {
			return nil, fmt.Errorf("combine[%d]: policy:*, agent-key:manage, bundle:act-for-user and bundle:upload-for-owner capabilities require repo \"*\" and no branches", i)
		}
		if len(rule.Branches) > 0 {
			rule.branchGlobs = make([]glob.Glob, 0, len(rule.Branches))
			for j, br := range rule.Branches {
				if strings.TrimSpace(br) == "" {
					return nil, fmt.Errorf("combine[%d].branches[%d]: branch pattern must not be empty", i, j)
				}
				bg, err := glob.Compile(br)
				if err != nil {
					return nil, fmt.Errorf("combine[%d].branches[%d]: invalid branch glob %q: %w", i, j, br, err)
				}
				rule.branchGlobs = append(rule.branchGlobs, bg)
			}
		}
	}

	if raw, ok := top["bundle_assignments"]; ok && !isNullJSON(raw) {
		if err := decodeStrict(raw, &p.BundleAssignments); err != nil {
			return nil, fmt.Errorf("decode bundle_assignments: %w", err)
		}
		if err := parseAssignments(p.BundleAssignments); err != nil {
			return nil, err
		}
	}

	return p, nil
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

// LoadFile reads, parses, and validates a policy file from disk.
func LoadFile(filePath string) (*Policy, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("read policy file %s: %w", filePath, err)
	}
	return Parse(data)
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
	if p == nil {
		return false
	}
	if _, valid := KnownCapabilities[capability]; !valid {
		return false
	}

	c = p.settle(c)
	if !explicitOnly(capability) && p.IsBootstrap(c) {
		return true
	}

	groupSet := p.groupSet(c)
	for i := range p.Combine {
		rule := &p.Combine[i]
		if rule.gives(capability, repo, branch) && p.matchesPrincipal(rule.Principals, c, groupSet) {
			return true
		}
	}
	return len(p.bundleGrants(c, groupSet, capability, repo, branch, true).Sources) > 0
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
// bundle:act-for-user or bundle:upload-for-owner.
func IsGlobalCapability(capability string) bool {
	return strings.HasPrefix(capability, policyCapPrefix) || capability == CapAgentKeyManage || explicitOnly(capability)
}

// explicitOnly reports whether only a rule that names capability grants it: "*"
// does not, and neither does being a super admin or bootstrap admin.
func explicitOnly(capability string) bool {
	return capability == CapActForUser || capability == CapBundleUploadForOwner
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

// gives reports whether r lets its principals exercise capability on repo (and
// optional branch).
func (r *Rule) gives(capability, repo, branch string) bool {
	if IsGlobalCapability(capability) && (r.Repo != "*" || len(r.Branches) > 0) {
		return false
	}
	return matchRepo(r, repo) && matchBranch(r, branch) && ruleGrants(r, capability)
}

func matchRepo(rule *Rule, repo string) bool {
	if rule.Repo == "*" {
		return true
	}
	if repo == "" || rule.repoGlob == nil {
		return false
	}
	return rule.repoGlob.Match(repo)
}

func matchBranch(rule *Rule, branch string) bool {
	if len(rule.branchGlobs) == 0 || branch == "" {
		return true
	}
	for _, bg := range rule.branchGlobs {
		if bg.Match(branch) {
			return true
		}
	}
	return false
}

// ruleGrants reports whether rule names capability. "*" stands for one of
// namedCapabilities only in rules for every repository and branch, and never for
// capabilities that are explicitOnly.
func ruleGrants(rule *Rule, capability string) bool {
	if explicitOnly(capability) {
		return slices.Contains(rule.Capabilities, capability)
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
