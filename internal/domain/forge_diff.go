package domain

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Work-Fort/Combine/internal/domain/glob"
)

// Limits of desired forge settings.
const (
	MaxForgeBranchRules    = 50
	MaxForgeRuleApprovals  = 10
	maxForgeListLen        = 100
	maxForgeStringLen      = 1024
	ForgeBypassModeAlways  = "always"
	ForgeBypassModePROnly  = "pull_request"
	forgeFeatureBranchTest = "feat/combine-publish-probe"
)

// Statuses of a ForgeDiffEntry.
const (
	ForgeDiffMatch   = "match"
	ForgeDiffDiffers = "differs"
	ForgeDiffUnknown = "unknown"
	ForgeDiffMissing = "missing"
	ForgeDiffExtra   = "extra"
)

// ForgeDiffEntry compares one managed field.
type ForgeDiffEntry struct {
	// Path is e.g. "settings.description" or
	// "branch_rules[protect-trunk].required_approvals".
	Path    string `json:"path"`
	Status  string `json:"status"`
	Desired any    `json:"desired,omitempty"`
	Live    any    `json:"live,omitempty"`
}

// ForgeDiff is the field-by-field difference of desired and live settings.
type ForgeDiff struct {
	Entries []ForgeDiffEntry `json:"entries"`
	// Drifted counts differing, missing and extra entries.
	Drifted int `json:"drifted"`
	// Unknown counts entries the forge would not show.
	Unknown int `json:"unknown"`
}

func (d *ForgeDiff) add(e ForgeDiffEntry) {
	switch e.Status {
	case ForgeDiffDiffers, ForgeDiffMissing, ForgeDiffExtra:
		d.Drifted++
	case ForgeDiffUnknown:
		d.Unknown++
	}
	d.Entries = append(d.Entries, e)
}

// NormalizeForgeSettings sorts the set-like lists of s in place.
func NormalizeForgeSettings(s *ForgeRepoSettings) {
	if s == nil {
		return
	}
	if s.Topics != nil {
		t := slices.Clone(*s.Topics)
		slices.Sort(t)
		s.Topics = &t
	}
	if s.MergeMethods != nil {
		m := slices.Clone(*s.MergeMethods)
		slices.Sort(m)
		s.MergeMethods = &m
	}
	slices.Sort(s.Unknown)
}

// NormalizeForgeRule sorts the set-like lists of r in place and fills in
// default bypass modes.
func NormalizeForgeRule(r *ForgeBranchRule) {
	r.Targets = slices.Clone(r.Targets)
	slices.Sort(r.Targets)
	if r.RequiredStatusChecks != nil {
		c := slices.Clone(*r.RequiredStatusChecks)
		slices.Sort(c)
		r.RequiredStatusChecks = &c
	}
	if r.BypassActors != nil {
		a := slices.Clone(*r.BypassActors)
		for i := range a {
			if a[i].Mode == "" {
				a[i].Mode = ForgeBypassModeAlways
			}
		}
		slices.SortFunc(a, func(x, y ForgeBypassActor) int {
			return cmp.Or(cmp.Compare(x.Type, y.Type), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Mode, y.Mode))
		})
		r.BypassActors = &a
	}
	slices.Sort(r.Unknown)
	slices.Sort(r.Unmodeled)
}

// NormalizeForgeRules normalizes every rule and sorts them by name.
func NormalizeForgeRules(rules []ForgeBranchRule) {
	for i := range rules {
		NormalizeForgeRule(&rules[i])
	}
	slices.SortFunc(rules, func(a, b ForgeBranchRule) int { return cmp.Compare(a.Name, b.Name) })
}

func invalidForge(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidForgeSettings, fmt.Sprintf(format, args...))
}

func checkForgeString(field, v string, required bool) error {
	switch {
	case required && strings.TrimSpace(v) == "":
		return invalidForge("%s must not be empty", field)
	case len(v) > maxForgeStringLen:
		return invalidForge("%s is longer than %d characters", field, maxForgeStringLen)
	case strings.ContainsFunc(v, func(r rune) bool { return r < ' ' }):
		return invalidForge("%s contains control characters", field)
	}
	return nil
}

func checkForgeList(field string, list []string) error {
	if len(list) > maxForgeListLen {
		return invalidForge("%s has more than %d entries", field, maxForgeListLen)
	}
	seen := make(map[string]bool, len(list))
	for _, v := range list {
		if err := checkForgeString(field, v, true); err != nil {
			return err
		}
		if seen[v] {
			return invalidForge("%s lists %q twice", field, v)
		}
		seen[v] = true
	}
	return nil
}

// ValidateForgeDesired checks d and normalizes it in place.
func ValidateForgeDesired(d *ForgeDesiredSettings) error {
	if s := d.Settings; s != nil {
		if len(s.Unknown) > 0 {
			return invalidForge("settings.unknown is reported by forges and cannot be set")
		}
		if s.DefaultBranch != nil {
			if err := checkForgeString("settings.default_branch", *s.DefaultBranch, true); err != nil {
				return err
			}
		}
		if s.Description != nil {
			if err := checkForgeString("settings.description", *s.Description, false); err != nil {
				return err
			}
		}
		if s.Homepage != nil {
			if err := checkForgeString("settings.homepage", *s.Homepage, false); err != nil {
				return err
			}
		}
		if s.Topics != nil {
			if err := checkForgeList("settings.topics", *s.Topics); err != nil {
				return err
			}
		}
		if s.MergeMethods != nil {
			if len(*s.MergeMethods) == 0 {
				return invalidForge("settings.merge_methods must allow at least one method")
			}
			seen := map[MergeMethod]bool{}
			for _, m := range *s.MergeMethods {
				if m != MergeMethodMerge && m != MergeMethodSquash && m != MergeMethodRebase || seen[m] {
					return invalidForge("settings.merge_methods: %q is not merge, squash or rebase, or is listed twice", m)
				}
				seen[m] = true
			}
		}
		NormalizeForgeSettings(s)
	}

	if len(d.BranchRules) > MaxForgeBranchRules {
		return invalidForge("more than %d branch rules", MaxForgeBranchRules)
	}
	names := map[string]bool{}
	for i := range d.BranchRules {
		r := &d.BranchRules[i]
		if err := validateForgeRule(r); err != nil {
			return err
		}
		if names[r.Name] {
			return invalidForge("branch rule %q is listed twice", r.Name)
		}
		names[r.Name] = true
	}
	NormalizeForgeRules(d.BranchRules)
	return nil
}

func validateForgeRule(r *ForgeBranchRule) error {
	if err := checkForgeString("branch rule name", r.Name, true); err != nil {
		return err
	}
	field := func(f string) string { return "branch_rules[" + r.Name + "]." + f }
	if len(r.Unknown) > 0 || len(r.Unmodeled) > 0 {
		return invalidForge("%s and unmodeled are reported by forges and cannot be set", field("unknown"))
	}
	if len(r.Targets) == 0 {
		return invalidForge("%s must name at least one branch pattern", field("targets"))
	}
	if err := checkForgeList(field("targets"), r.Targets); err != nil {
		return err
	}
	for _, t := range r.Targets {
		pattern := strings.TrimPrefix(t, "!")
		if strings.HasPrefix(pattern, "~") && pattern != ForgeTargetDefaultBranch && pattern != ForgeTargetAllBranches {
			return invalidForge("%s: unknown special target %q (use %s or %s)", field("targets"), t, ForgeTargetDefaultBranch, ForgeTargetAllBranches)
		}
		if _, err := glob.Compile(pattern, '/'); err != nil {
			return invalidForge("%s: invalid pattern %q", field("targets"), t)
		}
	}
	if r.RequiredApprovals != nil && (*r.RequiredApprovals < 0 || *r.RequiredApprovals > MaxForgeRuleApprovals) {
		return invalidForge("%s must be from 0 to %d", field("required_approvals"), MaxForgeRuleApprovals)
	}
	if r.RequiredStatusChecks != nil {
		if err := checkForgeList(field("required_status_checks"), *r.RequiredStatusChecks); err != nil {
			return err
		}
	}
	if r.BypassActors != nil {
		if len(*r.BypassActors) > maxForgeListLen {
			return invalidForge("%s has more than %d entries", field("bypass_actors"), maxForgeListLen)
		}
		for _, a := range *r.BypassActors {
			if !slices.Contains(ForgeActorTypes, a.Type) {
				return invalidForge("%s: type %q is not one of %s", field("bypass_actors"), a.Type, strings.Join(ForgeActorTypes, ", "))
			}
			if a.Type != ForgeActorOrgAdmin {
				if err := checkForgeString(field("bypass_actors")+".id", a.ID, true); err != nil {
					return err
				}
			}
			if a.Mode != "" && a.Mode != ForgeBypassModeAlways && a.Mode != ForgeBypassModePROnly {
				return invalidForge("%s: mode %q is not %s or %s", field("bypass_actors"), a.Mode, ForgeBypassModeAlways, ForgeBypassModePROnly)
			}
		}
	}
	NormalizeForgeRule(r)
	return nil
}

// settingValues returns the value of every field of s; nil means not set.
func settingValues(s *ForgeRepoSettings) map[string]any {
	v := make(map[string]any, len(ForgeRepoSettingFields))
	if s == nil {
		return v
	}
	put := func(name string, ok bool, val any) {
		if ok {
			v[name] = val
		}
	}
	put(ForgeFieldDefaultBranch, s.DefaultBranch != nil, deref(s.DefaultBranch))
	put(ForgeFieldDescription, s.Description != nil, deref(s.Description))
	put(ForgeFieldHomepage, s.Homepage != nil, deref(s.Homepage))
	put(ForgeFieldTopics, s.Topics != nil, deref(s.Topics))
	put(ForgeFieldMergeMethods, s.MergeMethods != nil, deref(s.MergeMethods))
	put(ForgeFieldDeleteBranchOnMerge, s.DeleteBranchOnMerge != nil, deref(s.DeleteBranchOnMerge))
	return v
}

// ruleValues returns the value of every field of r; nil means not set.
func ruleValues(r *ForgeBranchRule) map[string]any {
	v := map[string]any{ForgeRuleTargets: r.Targets}
	put := func(name string, ok bool, val any) {
		if ok {
			v[name] = val
		}
	}
	put(ForgeRuleRequirePullRequest, r.RequirePullRequest != nil, deref(r.RequirePullRequest))
	put(ForgeRuleRequiredApprovals, r.RequiredApprovals != nil, deref(r.RequiredApprovals))
	put(ForgeRuleRequiredStatusChecks, r.RequiredStatusChecks != nil, deref(r.RequiredStatusChecks))
	put(ForgeRuleBlockForcePush, r.BlockForcePush != nil, deref(r.BlockForcePush))
	put(ForgeRuleBlockDeletion, r.BlockDeletion != nil, deref(r.BlockDeletion))
	put(ForgeRuleLinearHistory, r.LinearHistory != nil, deref(r.LinearHistory))
	put(ForgeRuleBypassActors, r.BypassActors != nil, deref(r.BypassActors))
	return v
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func diffFields(d *ForgeDiff, prefix string, fields []string, desired, live map[string]any, unknown []string) {
	for _, f := range fields {
		want, managed := desired[f]
		if !managed {
			continue
		}
		e := ForgeDiffEntry{Path: prefix + f, Desired: want}
		got, known := live[f]
		switch {
		case !known || slices.Contains(unknown, f):
			e.Status = ForgeDiffUnknown
		case reflect.DeepEqual(want, got):
			e.Status, e.Live = ForgeDiffMatch, got
		default:
			e.Status, e.Live = ForgeDiffDiffers, got
		}
		d.add(e)
	}
}

// DiffForge compares the managed fields of desired with live. Fields the
// forge would not show are reported as unknown, never as different.
func DiffForge(desired ForgeDesiredSettings, live ForgeState) *ForgeDiff {
	d := &ForgeDiff{Entries: []ForgeDiffEntry{}}
	if desired.Settings != nil {
		want, got := *desired.Settings, live.Settings
		NormalizeForgeSettings(&want)
		NormalizeForgeSettings(&got)
		diffFields(d, "settings.", ForgeRepoSettingFields, settingValues(&want), settingValues(&got), got.Unknown)
	}
	if desired.BranchRules == nil {
		return d
	}

	want := slices.Clone(desired.BranchRules)
	NormalizeForgeRules(want)
	if slices.Contains(live.Unknown, ForgeBranchRulesField) {
		for _, r := range want {
			d.add(ForgeDiffEntry{Path: "branch_rules[" + r.Name + "]", Status: ForgeDiffUnknown, Desired: r})
		}
		return d
	}
	got := slices.Clone(live.BranchRules)
	NormalizeForgeRules(got)
	byName := make(map[string]*ForgeBranchRule, len(got))
	for i := range got {
		byName[got[i].Name] = &got[i]
	}
	for i := range want {
		r := &want[i]
		prefix := "branch_rules[" + r.Name + "]"
		l := byName[r.Name]
		if l == nil {
			d.add(ForgeDiffEntry{Path: prefix, Status: ForgeDiffMissing, Desired: *r})
			continue
		}
		delete(byName, r.Name)
		diffFields(d, prefix+".", ForgeBranchRuleFields, ruleValues(r), ruleValues(l), l.Unknown)
	}
	for _, l := range got {
		if _, extra := byName[l.Name]; extra {
			d.add(ForgeDiffEntry{Path: "branch_rules[" + l.Name + "]", Status: ForgeDiffExtra, Live: l})
		}
	}
	return d
}

// ForgePublishTarget describes the branches Combine publishes to on a forge.
type ForgePublishTarget struct {
	// DefaultBranch is the repository's trunk.
	DefaultBranch string
	// Trunks are the trunk branch names and patterns (upstream public
	// branches) besides DefaultBranch.
	Trunks []string
	// AllowTrunkPush is true when Combine publishes to the trunks.
	AllowTrunkPush bool
	// AllowTrunkForcePush is true when Combine may force-publish them.
	AllowTrunkForcePush bool
	// Identities are the forge actors Combine publishes as.
	Identities []ForgeBypassActor
}

// CheckForgeLockout refuses branch rules that would stop Combine publishing:
// a rule on a branch Combine publishes to (feature branches always, the trunk
// when trunk pushes are allowed) that requires pull requests, approvals or
// status checks, or blocks force-pushes Combine makes, unless its bypass list
// always lets one of Combine's publish identities through.
func CheckForgeLockout(rules []ForgeBranchRule, t ForgePublishTarget) error {
	for _, r := range rules {
		feature := ruleMatches(r.Targets, forgeFeatureBranchTest, t.DefaultBranch)
		trunk := ""
		if t.AllowTrunkPush {
			for _, b := range append([]string{t.DefaultBranch}, t.Trunks...) {
				if b != "" && t.matchesTrunk(r.Targets, b) {
					trunk = b
					break
				}
			}
		}
		if !feature && trunk == "" {
			continue
		}
		var blocks []string
		if isTrue(r.RequirePullRequest) {
			blocks = append(blocks, "requires pull requests")
		}
		if r.RequiredApprovals != nil && *r.RequiredApprovals > 0 {
			blocks = append(blocks, "requires approvals")
		}
		if r.RequiredStatusChecks != nil && len(*r.RequiredStatusChecks) > 0 {
			blocks = append(blocks, "requires status checks")
		}
		if isTrue(r.BlockForcePush) && (feature || t.AllowTrunkForcePush) {
			blocks = append(blocks, "blocks force pushes")
		}
		if len(blocks) == 0 || bypasses(r.BypassActors, t.Identities) {
			continue
		}
		where := "feature branches Combine publishes"
		if trunk != "" {
			where = fmt.Sprintf("trunk branch %q, which Combine publishes to (upstream_allow_trunk_push)", trunk)
		}
		if len(t.Identities) == 0 {
			return fmt.Errorf("%w: rule %q %s on %s; set forge_publish_identity to Combine's forge identity and add it to the rule's bypass_actors", ErrForgeLockout, r.Name, strings.Join(blocks, " and "), where)
		}
		ids := make([]string, len(t.Identities))
		for i, a := range t.Identities {
			ids[i] = a.Type + ":" + a.ID
		}
		return fmt.Errorf("%w: rule %q %s on %s; add Combine's publish identity (%s) to its bypass_actors with mode always", ErrForgeLockout, r.Name, strings.Join(blocks, " and "), where, strings.Join(ids, " or "))
	}
	return nil
}

func isTrue(b *bool) bool { return b != nil && *b }

func bypasses(actors *[]ForgeBypassActor, ids []ForgeBypassActor) bool {
	if actors == nil {
		return false
	}
	for _, a := range *actors {
		if a.Mode != "" && a.Mode != ForgeBypassModeAlways {
			continue
		}
		for _, id := range ids {
			if a.Type == id.Type && a.ID == id.ID {
				return true
			}
		}
	}
	return false
}

// ruleMatches reports whether targets cover branch. A target that is itself a
// pattern equal to branch (an upstream public branch glob) also counts.
func ruleMatches(targets []string, branch, defaultBranch string) bool {
	match := func(pattern string) bool {
		switch pattern {
		case ForgeTargetAllBranches:
			return true
		case ForgeTargetDefaultBranch:
			return branch == defaultBranch && branch != ""
		}
		if pattern == branch {
			return true
		}
		g, err := glob.Compile(pattern, '/')
		return err == nil && g.Match(branch)
	}
	included := false
	for _, t := range targets {
		if p, excl := strings.CutPrefix(t, "!"); excl {
			if match(p) {
				return false
			}
		} else if match(t) {
			included = true
		}
	}
	return included
}

// ParseForgePublishIdentities parses the forge_publish_identity setting: a
// comma-separated list of [owner=]type:id entries. Entries with an owner apply
// to that owner's repositories only.
func ParseForgePublishIdentities(v string) (map[string][]ForgeBypassActor, error) {
	out := map[string][]ForgeBypassActor{}
	for entry := range strings.SplitSeq(v, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		owner, actor, found := strings.Cut(entry, "=")
		if !found {
			owner, actor = "", entry
		}
		typ, id, ok := strings.Cut(strings.TrimSpace(actor), ":")
		typ, id = strings.TrimSpace(typ), strings.TrimSpace(id)
		if !ok || id == "" || !slices.Contains(ForgeActorTypes, typ) {
			return nil, fmt.Errorf("entry %q must be [owner=]type:id with type one of %s", entry, strings.Join(ForgeActorTypes, ", "))
		}
		owner = strings.ToLower(strings.TrimSpace(owner))
		if found && owner == "" {
			return nil, errors.New("entry " + entry + " has an empty owner")
		}
		out[owner] = append(out[owner], ForgeBypassActor{Type: typ, ID: id})
	}
	return out, nil
}

// ForgePublishIdentitiesFor returns the identities for owner's repositories.
func ForgePublishIdentitiesFor(all map[string][]ForgeBypassActor, owner string) []ForgeBypassActor {
	if ids, ok := all[strings.ToLower(owner)]; ok {
		return ids
	}
	return all[""]
}

// TrunkBranches returns the trunk branches of t: its default branch and the
// upstream public branches, the same ones CheckForgeLockout treats as trunk,
// whether or not Combine publishes to them.
func (t ForgePublishTarget) TrunkBranches() []string {
	out := make([]string, 0, len(t.Trunks)+1)
	for _, b := range append([]string{t.DefaultBranch}, t.Trunks...) {
		if b != "" {
			out = append(out, b)
		}
	}
	return out
}

// matchesTrunk reports whether targets cover the trunk branch b. If the
// default branch is unknown, every trunk counts as ~DEFAULT_BRANCH.
func (t ForgePublishTarget) matchesTrunk(targets []string, b string) bool {
	return ruleMatches(targets, b, cmp.Or(t.DefaultBranch, b))
}

// TrunkBypassChanges returns the names of the rules in next that apply to a
// trunk branch of t and whose bypass actors differ from those of the rule of
// the same name in prev (none if prev had no such trunk rule). An unset and an
// empty bypass list differ: the first leaves the forge's list alone.
func TrunkBypassChanges(prev, next []ForgeBranchRule, t ForgePublishTarget) []string {
	trunks := t.TrunkBranches()
	onTrunk := func(r ForgeBranchRule) bool {
		return slices.ContainsFunc(trunks, func(b string) bool { return t.matchesTrunk(r.Targets, b) })
	}
	before := map[string]*[]ForgeBypassActor{}
	for _, r := range prev {
		if onTrunk(r) {
			before[r.Name] = r.BypassActors
		}
	}
	var out []string
	for _, r := range next {
		if onTrunk(r) && !sameBypass(before[r.Name], r.BypassActors) {
			out = append(out, r.Name)
		}
	}
	return out
}

func sameBypass(a, b *[]ForgeBypassActor) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	key := func(list []ForgeBypassActor) []string {
		out := make([]string, len(list))
		for i, x := range list {
			mode := x.Mode
			if mode == "" {
				mode = "always"
			}
			out[i] = x.Type + "\x00" + x.ID + "\x00" + mode
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(key(*a), key(*b))
}
