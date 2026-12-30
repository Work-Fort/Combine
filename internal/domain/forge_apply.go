package domain

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Planning how to make a forge match the desired settings. It is offline: no route,
// command or real forge uses it yet. See docs/2026-12-30-forge-apply-design.md.

var (
	// ErrForgeApplyRefused matches every ForgeApplyRefusedError.
	ErrForgeApplyRefused = errors.New("forge apply refused")
	// ErrForgeApplyIncomplete is returned with a result in which not every
	// operation is applied.
	ErrForgeApplyIncomplete = errors.New("forge apply is incomplete")
	// ErrForgeWriteRejected says that the forge certainly didn't make a change. An
	// adapter wraps it only if it knows. After any other error, nobody knows.
	ErrForgeWriteRejected = errors.New("the forge did not make the change")
)

// ForgeApplyMode says whether to write. There is no default.
type ForgeApplyMode string

// The modes. Every other value, the empty one included, is refused.
const (
	ForgeApplyPreview ForgeApplyMode = "PREVIEW"
	ForgeApplyApply   ForgeApplyMode = "APPLY"
)

// ForgeApplyRefusal is why an apply was refused. Nothing was written.
type ForgeApplyRefusal string

// The reasons of a ForgeApplyRefusedError.
const (
	ForgeApplyRefusedMode         ForgeApplyRefusal = "invalid_mode"
	ForgeApplyRefusedRequest      ForgeApplyRefusal = "invalid_request"
	ForgeApplyRefusedRevision     ForgeApplyRefusal = "revision_mismatch"
	ForgeApplyRefusedDisabled     ForgeApplyRefusal = "writes_disabled"
	ForgeApplyRefusedDrift        ForgeApplyRefusal = "drift"
	ForgeApplyRefusedLockout      ForgeApplyRefusal = "lockout"
	ForgeApplyRefusedCollision    ForgeApplyRefusal = "ambiguous_rule_name"
	ForgeApplyRefusedOwnership    ForgeApplyRefusal = "unknown_ownership"
	ForgeApplyRefusedLossy        ForgeApplyRefusal = "lossy_rule"
	ForgeApplyRefusedUnreadable   ForgeApplyRefusal = "unknown_live_state"
	ForgeApplyRefusedUnsupported  ForgeApplyRefusal = "unsupported"
	ForgeApplyRefusedInvalid      ForgeApplyRefusal = "invalid_desired_settings"
	ForgeApplyRefusedUnreconciled ForgeApplyRefusal = "unreconciled_writes"
	ForgeApplyRefusedUnavailable  ForgeApplyRefusal = "unavailable"
)

// ForgeApplyRefusedError is a refusal before any write. It matches
// ErrForgeApplyRefused and its cause.
type ForgeApplyRefusedError struct {
	Reason ForgeApplyRefusal
	Detail string
	Err    error
}

func (e *ForgeApplyRefusedError) Error() string {
	return fmt.Sprintf("%s (%s): %s", ErrForgeApplyRefused, e.Reason, e.Detail)
}

// Is makes errors.Is(err, ErrForgeApplyRefused) true.
func (e *ForgeApplyRefusedError) Is(target error) bool { return target == ErrForgeApplyRefused }

func (e *ForgeApplyRefusedError) Unwrap() error { return e.Err }

func refuseApply(reason ForgeApplyRefusal, format string, args ...any) error {
	err := fmt.Errorf(format, args...)
	return &ForgeApplyRefusedError{Reason: reason, Detail: err.Error(), Err: errors.Unwrap(err)}
}

// ForgeUpstreamIdentity is the repository on a forge that a plan is for.
type ForgeUpstreamIdentity struct {
	Forge string `json:"forge"`
	// RepoID is ForgeRepoInfo.ID, which a new repository with the same name
	// doesn't have.
	RepoID string       `json:"repo_id"`
	Ref    ForgeRepoRef `json:"ref"`
}

// ForgeRuleOwnership says who defines a rule. The zero value is unknown.
type ForgeRuleOwnership string

// The known owners of a rule.
const (
	// ForgeRuleRepoOwned means that the forge says that the repository itself
	// defines the rule.
	ForgeRuleRepoOwned ForgeRuleOwnership = "repository"
	// ForgeRuleInherited means that an organization or another parent does.
	ForgeRuleInherited ForgeRuleOwnership = "inherited"
)

// ForgeOpaqueField is configuration that only the forge understands. Combine keeps
// it as it is.
type ForgeOpaqueField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ForgeLiveRule is a branch rule as its forge has it.
type ForgeLiveRule struct {
	// ID is the forge's own. Rules are changed and deleted by it, never by name.
	ID        string             `json:"id"`
	Ownership ForgeRuleOwnership `json:"ownership"`
	// Source names who defines the rule, such as an organization.
	Source string `json:"source,omitempty"`
	// Version changes with the rule, if the forge has such a thing.
	Version string          `json:"version,omitempty"`
	Rule    ForgeBranchRule `json:"rule"`
	// Opaque has the fields that Rule can't express and that an update keeps.
	Opaque []ForgeOpaqueField `json:"opaque,omitempty"`
	// Lossy says what an update could not keep. Such a rule is never written.
	Lossy []string `json:"lossy,omitempty"`
}

// ForgeLiveState is what a forge has now, with what is needed to change it safely.
// ForgeState is the shorter view for people.
type ForgeLiveState struct {
	Upstream ForgeUpstreamIdentity `json:"upstream"`
	Settings ForgeRepoSettings     `json:"settings"`
	// OpaqueSettings are configuration only: no counters or times of activity,
	// which would look like drift.
	OpaqueSettings []ForgeOpaqueField `json:"opaque_settings,omitempty"`
	// Rules has the rules of the repository and the inherited ones.
	Rules []ForgeLiveRule `json:"rules"`
	// Unknown is ["branch_rules"] if the rules could not all be read.
	Unknown   []string  `json:"unknown,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
}

// Fingerprint identifies everything in s but the time it was read.
func (s ForgeLiveState) Fingerprint() (string, error) {
	s = canonicalLiveState(s)
	s.FetchedAt = time.Time{}
	return forgeDigest(s)
}

// ForgeLockoutApproval is somebody's stored decision to apply one desired revision
// although it locks Combine out. It is never derived from a note, an author or the
// audit trail.
type ForgeLockoutApproval struct {
	RepoID       int64  `json:"repo_id"`
	Revision     int64  `json:"revision"`
	AllowLockout bool   `json:"allow_lockout"`
	ApprovedBy   string `json:"approved_by"`
}

func (a *ForgeLockoutApproval) covers(repoID, revision int64) bool {
	return a != nil && a.AllowLockout && a.RepoID == repoID && a.Revision == revision && revision > 0
}

// ForgeApplyInputs is what Combine wants for a repository now.
type ForgeApplyInputs struct {
	RepoID int64
	// Upstream is the repository to read and write.
	Upstream ForgeRepoRef
	// Revision is the newest desired revision, and Desired its settings.
	Revision int64
	Desired  ForgeDesiredSettings
	// Publish is where Combine publishes now, for the lockout guard.
	Publish ForgePublishTarget
	// LockoutApproval is nil if nobody approved a lockout.
	LockoutApproval *ForgeLockoutApproval
	// WritesEnabled is the switch of the server and of the repository together. The
	// right repo:forge_admin doesn't imply it.
	WritesEnabled bool
}

// ForgeApplyOpKind is what an operation does.
type ForgeApplyOpKind string

// The kinds of operations.
const (
	ForgeApplyCreateRule     ForgeApplyOpKind = "create_rule"
	ForgeApplyUpdateRule     ForgeApplyOpKind = "update_rule"
	ForgeApplyUpdateSettings ForgeApplyOpKind = "update_settings"
	ForgeApplyDeleteRule     ForgeApplyOpKind = "delete_rule"
)

// ForgeApplyOperation is one write. A nil field of Settings and Rule is not to be
// changed; an empty list clears.
type ForgeApplyOperation struct {
	Kind ForgeApplyOpKind `json:"kind"`
	// RuleID is empty for settings and for a new rule.
	RuleID   string `json:"rule_id,omitempty"`
	RuleName string `json:"rule_name,omitempty"`
	// Fields are the fields that are set.
	Fields   []string           `json:"fields,omitempty"`
	Settings *ForgeRepoSettings `json:"settings,omitempty"`
	Rule     *ForgeBranchRule   `json:"rule,omitempty"`
	// The state that the operation was planned for.
	BeforeSettings       *ForgeRepoSettings `json:"before_settings,omitempty"`
	BeforeOpaqueSettings []ForgeOpaqueField `json:"before_opaque_settings,omitempty"`
	BeforeRule           *ForgeLiveRule     `json:"before_rule,omitempty"`
}

// ForgeApplyBinding is what a reviewed plan is for.
type ForgeApplyBinding struct {
	RepoID          int64                 `json:"repo_id"`
	Upstream        ForgeUpstreamIdentity `json:"upstream"`
	DesiredRevision int64                 `json:"desired_revision"`
	LiveFingerprint string                `json:"live_fingerprint"`
}

// ForgeApplyPlan is what an apply would write, in order.
type ForgeApplyPlan struct {
	Binding    ForgeApplyBinding     `json:"binding"`
	Operations []ForgeApplyOperation `json:"operations"`
	// LockoutOverride is the lockout that the approval of this revision allows.
	LockoutOverride string `json:"lockout_override,omitempty"`
}

// Token identifies the binding, the operations and an overridden lockout. It is no
// secret and gives no rights: an apply plans again and compares.
func (p ForgeApplyPlan) Token() (string, error) {
	d, err := forgeDigest(p)
	return "fap1:" + d, err
}

// ForgeSettingsWriter is the port to a forge for applying settings. It is separate
// from Forge, so that no adapter writes just because it reads.
type ForgeSettingsWriter interface {
	Kind() string
	Capabilities() ForgeCapabilities
	// ReadForgeLive reads the state from the forge, never from a cache. A field or
	// rule that it can't read or keep is marked, never left out.
	ReadForgeLive(ctx context.Context, repo ForgeRepoRef) (*ForgeLiveState, error)
	// WriteForgeOperation makes one change, once and without retries. It refuses
	// with ErrForgeWriteRejected if the repository has another ID, or if the object
	// is no longer the one in the operation's Before fields. It keeps every field
	// that the operation doesn't set. An error that doesn't match
	// ErrForgeWriteRejected means that the change may have been made.
	WriteForgeOperation(ctx context.Context, repo ForgeUpstreamIdentity, op ForgeApplyOperation) error
}

func forgeDigest(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// PlanForgeApply plans how to make live match in.Desired, or refuses with a
// ForgeApplyRefusedError. It changes neither argument.
func PlanForgeApply(in ForgeApplyInputs, live ForgeLiveState, caps ForgeCapabilities) (*ForgeApplyPlan, error) {
	if in.RepoID <= 0 || in.Revision <= 0 {
		return nil, refuseApply(ForgeApplyRefusedRevision, "repository %d has no desired revision to apply", in.RepoID)
	}
	if live.Upstream.RepoID == "" || live.Upstream.Forge == "" {
		return nil, refuseApply(ForgeApplyRefusedUnreadable, "the forge doesn't identify the repository")
	}
	if live.Upstream.Ref != in.Upstream {
		return nil, refuseApply(ForgeApplyRefusedDrift, "the upstream %s is now %s", in.Upstream, live.Upstream.Ref)
	}
	desired := ForgeDesiredSettings{BranchRules: slices.Clone(in.Desired.BranchRules)}
	if in.Desired.Settings != nil {
		s := *in.Desired.Settings
		desired.Settings = &s
	}
	if err := ValidateForgeDesired(&desired); err != nil {
		return nil, refuseApply(ForgeApplyRefusedInvalid, "%w", err)
	}
	live = canonicalLiveState(live)
	fingerprint, err := live.Fingerprint()
	if err != nil {
		return nil, err
	}
	plan := &ForgeApplyPlan{
		Binding:    ForgeApplyBinding{RepoID: in.RepoID, Upstream: live.Upstream, DesiredRevision: in.Revision, LiveFingerprint: fingerprint},
		Operations: []ForgeApplyOperation{},
	}
	settings, err := planSettings(desired.Settings, live, caps)
	if err != nil {
		return nil, err
	}
	rules, target, err := planRules(desired.BranchRules, live, caps)
	if err != nil {
		return nil, err
	}
	// Protection is added before it is taken away.
	plan.Operations = append(plan.Operations, rules...)
	if settings != nil {
		plan.Operations = append(plan.Operations, *settings)
	}
	slices.SortStableFunc(plan.Operations, func(a, b ForgeApplyOperation) int {
		return cmp.Compare(applyOrder(a.Kind), applyOrder(b.Kind))
	})

	publish := in.Publish
	publish.Trunks = slices.Clone(publish.Trunks)
	if settings != nil && settings.Settings.DefaultBranch != nil {
		// Every rule on ~DEFAULT_BRANCH moves, also those that Combine doesn't manage.
		if slices.Contains(live.Unknown, ForgeBranchRulesField) {
			return nil, refuseApply(ForgeApplyRefusedUnreadable, "the default branch can't change while the branch rules are unknown")
		}
		managed := desired.BranchRules != nil
		for _, r := range live.Rules {
			if !managed || r.Ownership != ForgeRuleRepoOwned {
				target = append(target, r.Rule)
			}
		}
	}
	setPublishDefault(&publish, desired.Settings, live.Settings)
	if err := CheckForgeLockout(target, publish); err != nil {
		if !in.LockoutApproval.covers(in.RepoID, in.Revision) {
			return nil, refuseApply(ForgeApplyRefusedLockout, "%w; desired revision %d has no approval for it", err, in.Revision)
		}
		plan.LockoutOverride = err.Error()
	}
	return plan, nil
}

func applyOrder(k ForgeApplyOpKind) int {
	return slices.Index([]ForgeApplyOpKind{ForgeApplyCreateRule, ForgeApplyUpdateRule, ForgeApplyUpdateSettings, ForgeApplyDeleteRule}, k)
}

// setPublishDefault makes t describe the trunks after the apply. The old default
// branch stays a trunk.
func setPublishDefault(t *ForgePublishTarget, desired *ForgeRepoSettings, live ForgeRepoSettings) {
	if desired != nil && desired.DefaultBranch != nil {
		if t.DefaultBranch != "" && t.DefaultBranch != *desired.DefaultBranch {
			t.Trunks = append(t.Trunks, t.DefaultBranch)
		}
		t.DefaultBranch = *desired.DefaultBranch
	} else if live.DefaultBranch != nil && *live.DefaultBranch != t.DefaultBranch {
		// ~DEFAULT_BRANCH is the forge's default branch, whatever Combine's is.
		if t.DefaultBranch != "" {
			t.Trunks = append(t.Trunks, t.DefaultBranch)
		}
		t.DefaultBranch = *live.DefaultBranch
	}
	if t.DefaultBranch == "" {
		t.Trunks = append(t.Trunks, "main", "master")
	}
}

func planSettings(desired *ForgeRepoSettings, live ForgeLiveState, caps ForgeCapabilities) (*ForgeApplyOperation, error) {
	if desired == nil {
		return nil, nil
	}
	want, got := canonicalSettings(*desired), live.Settings
	wantValues, gotValues := settingValues(&want), settingValues(&got)
	var changed []string
	for _, f := range ForgeRepoSettingFields {
		w, managed := wantValues[f]
		if !managed {
			continue
		}
		g, known := gotValues[f]
		switch {
		case !slices.Contains(caps.SettingFields, f):
			return nil, refuseApply(ForgeApplyRefusedUnsupported, "%w", Unsupported(live.Upstream.Forge, "setting "+f))
		case !known || slices.Contains(got.Unknown, f):
			return nil, refuseApply(ForgeApplyRefusedUnreadable, "the forge doesn't show the setting %s", f)
		case !reflect.DeepEqual(w, g):
			changed = append(changed, f)
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if !caps.WriteSettings {
		return nil, refuseApply(ForgeApplyRefusedUnsupported, "%w", Unsupported(live.Upstream.Forge, "writing repository settings"))
	}
	patch := pickSettings(want, changed)
	return &ForgeApplyOperation{
		Kind: ForgeApplyUpdateSettings, Fields: changed, Settings: &patch,
		BeforeSettings: &got, BeforeOpaqueSettings: live.OpaqueSettings,
	}, nil
}

// planRules returns the operations and the repository's own rules after them.
func planRules(desired []ForgeBranchRule, live ForgeLiveState, caps ForgeCapabilities) (ops []ForgeApplyOperation, target []ForgeBranchRule, err error) {
	if desired == nil {
		return nil, nil, nil
	}
	if slices.Contains(live.Unknown, ForgeBranchRulesField) {
		return nil, nil, refuseApply(ForgeApplyRefusedUnreadable, "the forge doesn't show all branch rules")
	}
	own, err := ownRules(desired, live.Rules)
	if err != nil {
		return nil, nil, err
	}

	for _, d := range desired {
		want := canonicalRule(d)
		wantValues := ruleValues(&want)
		for _, f := range ForgeBranchRuleFields {
			if _, managed := wantValues[f]; managed && !slices.Contains(caps.BranchRuleFields, f) {
				return nil, nil, refuseApply(ForgeApplyRefusedUnsupported, "%w", Unsupported(live.Upstream.Forge, "branch rule field "+f))
			}
		}
		before, exists := own[want.Name]
		if !exists {
			ops = append(ops, ForgeApplyOperation{Kind: ForgeApplyCreateRule, RuleName: want.Name, Fields: setFields(wantValues, nil), Rule: &want})
			target = append(target, want)
			continue
		}
		delete(own, want.Name)
		merged := mergeRule(before.Rule, want)
		target = append(target, merged)
		if changed := setFields(wantValues, ruleValues(&before.Rule)); len(changed) > 0 {
			patch := pickRule(want, changed)
			ops = append(ops, ForgeApplyOperation{Kind: ForgeApplyUpdateRule, RuleID: before.ID, RuleName: want.Name, Fields: changed, Rule: &patch, BeforeRule: &before})
		}
	}
	for _, before := range live.Rules {
		if _, extra := own[before.Rule.Name]; extra && before.Ownership == ForgeRuleRepoOwned {
			ops = append(ops, ForgeApplyOperation{Kind: ForgeApplyDeleteRule, RuleID: before.ID, RuleName: before.Rule.Name, BeforeRule: &before})
		}
	}
	if len(ops) > 0 && !caps.WriteBranchRules {
		return nil, nil, refuseApply(ForgeApplyRefusedUnsupported, "%w", Unsupported(live.Upstream.Forge, "writing branch rules"))
	}
	return ops, target, nil
}

// ownRules returns the repository's own rules by name. It refuses if any of them
// can't be written safely, or if a name could mean two rules.
func ownRules(desired []ForgeBranchRule, live []ForgeLiveRule) (map[string]ForgeLiveRule, error) {
	fold := func(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
	wanted := map[string]string{}
	for _, d := range desired {
		if other, ok := wanted[fold(d.Name)]; ok {
			return nil, refuseApply(ForgeApplyRefusedCollision, "the desired branch rules %q and %q differ only in case or spaces", other, d.Name)
		}
		wanted[fold(d.Name)] = d.Name
	}
	ids, names := map[string]bool{}, map[string][]ForgeLiveRule{}
	for _, l := range live {
		if l.ID == "" || ids[l.ID] {
			return nil, refuseApply(ForgeApplyRefusedOwnership, "branch rule %q has no ID of its own", l.Rule.Name)
		}
		ids[l.ID] = true
		if l.Ownership != ForgeRuleRepoOwned && l.Ownership != ForgeRuleInherited {
			return nil, refuseApply(ForgeApplyRefusedOwnership, "the forge doesn't say who defines branch rule %q (%s)", l.Rule.Name, l.ID)
		}
		names[fold(l.Rule.Name)] = append(names[fold(l.Rule.Name)], l)
	}
	own := map[string]ForgeLiveRule{}
	for _, l := range live {
		name, isWanted := wanted[fold(l.Rule.Name)]
		if l.Ownership == ForgeRuleInherited {
			if isWanted {
				return nil, refuseApply(ForgeApplyRefusedCollision, "desired branch rule %q has the name of an inherited rule of %s", name, cmp.Or(l.Source, "a parent"))
			}
			continue
		}
		if len(names[fold(l.Rule.Name)]) > 1 || isWanted && name != l.Rule.Name {
			return nil, refuseApply(ForgeApplyRefusedCollision, "the name of branch rule %q (%s) could mean another rule", l.Rule.Name, l.ID)
		}
		if lossy := lossyParts(l); len(lossy) > 0 {
			return nil, refuseApply(ForgeApplyRefusedLossy, "branch rule %q (%s) has parts that Combine can't keep: %s", l.Rule.Name, l.ID, strings.Join(lossy, ", "))
		}
		own[l.Rule.Name] = l
	}
	return own, nil
}

func lossyParts(l ForgeLiveRule) []string {
	parts := slices.Concat(l.Lossy, l.Rule.Unmodeled, l.Rule.Unknown)
	values := ruleValues(&l.Rule)
	for _, f := range ForgeBranchRuleFields {
		if _, known := values[f]; !known {
			parts = append(parts, f)
		}
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}

// setFields returns the fields of want that got doesn't have with the same value.
func setFields(want, got map[string]any) []string {
	var out []string
	for _, f := range ForgeBranchRuleFields {
		w, managed := want[f]
		if g, known := got[f]; managed && (!known || !reflect.DeepEqual(w, g)) {
			out = append(out, f)
		}
	}
	return out
}

func pick[T any](fields []string, name string, v *T) *T {
	if slices.Contains(fields, name) {
		return v
	}
	return nil
}

func pickSettings(s ForgeRepoSettings, fields []string) ForgeRepoSettings {
	return ForgeRepoSettings{
		DefaultBranch:       pick(fields, ForgeFieldDefaultBranch, s.DefaultBranch),
		Description:         pick(fields, ForgeFieldDescription, s.Description),
		Homepage:            pick(fields, ForgeFieldHomepage, s.Homepage),
		Topics:              pick(fields, ForgeFieldTopics, s.Topics),
		MergeMethods:        pick(fields, ForgeFieldMergeMethods, s.MergeMethods),
		DeleteBranchOnMerge: pick(fields, ForgeFieldDeleteBranchOnMerge, s.DeleteBranchOnMerge),
	}
}

func pickRule(r ForgeBranchRule, fields []string) ForgeBranchRule {
	out := ForgeBranchRule{
		Name:                 r.Name,
		RequirePullRequest:   pick(fields, ForgeRuleRequirePullRequest, r.RequirePullRequest),
		RequiredApprovals:    pick(fields, ForgeRuleRequiredApprovals, r.RequiredApprovals),
		RequiredStatusChecks: pick(fields, ForgeRuleRequiredStatusChecks, r.RequiredStatusChecks),
		BlockForcePush:       pick(fields, ForgeRuleBlockForcePush, r.BlockForcePush),
		BlockDeletion:        pick(fields, ForgeRuleBlockDeletion, r.BlockDeletion),
		LinearHistory:        pick(fields, ForgeRuleLinearHistory, r.LinearHistory),
		BypassActors:         pick(fields, ForgeRuleBypassActors, r.BypassActors),
	}
	if slices.Contains(fields, ForgeRuleTargets) {
		out.Targets = r.Targets
	}
	return out
}

func mergeSettings(before, patch ForgeRepoSettings) ForgeRepoSettings {
	before.DefaultBranch = cmp.Or(patch.DefaultBranch, before.DefaultBranch)
	before.Description = cmp.Or(patch.Description, before.Description)
	before.Homepage = cmp.Or(patch.Homepage, before.Homepage)
	before.Topics = cmp.Or(patch.Topics, before.Topics)
	before.MergeMethods = cmp.Or(patch.MergeMethods, before.MergeMethods)
	before.DeleteBranchOnMerge = cmp.Or(patch.DeleteBranchOnMerge, before.DeleteBranchOnMerge)
	return before
}

// mergeRule returns before with the fields that patch sets.
func mergeRule(before, patch ForgeBranchRule) ForgeBranchRule {
	if patch.Targets != nil {
		before.Targets = patch.Targets
	}
	before.RequirePullRequest = cmp.Or(patch.RequirePullRequest, before.RequirePullRequest)
	before.RequiredApprovals = cmp.Or(patch.RequiredApprovals, before.RequiredApprovals)
	before.RequiredStatusChecks = cmp.Or(patch.RequiredStatusChecks, before.RequiredStatusChecks)
	before.BlockForcePush = cmp.Or(patch.BlockForcePush, before.BlockForcePush)
	before.BlockDeletion = cmp.Or(patch.BlockDeletion, before.BlockDeletion)
	before.LinearHistory = cmp.Or(patch.LinearHistory, before.LinearHistory)
	before.BypassActors = cmp.Or(patch.BypassActors, before.BypassActors)
	return before
}

// The canonical functions return copies with sorted lists, in which a list that is
// set but empty is never nil: nil and empty mean different things here.

func canonicalSettings(s ForgeRepoSettings) ForgeRepoSettings {
	s.Unknown = sortedOrNil(s.Unknown)
	NormalizeForgeSettings(&s)
	s.Topics, s.MergeMethods = neverNil(s.Topics), neverNil(s.MergeMethods)
	return s
}

func canonicalRule(r ForgeBranchRule) ForgeBranchRule {
	r.Unknown, r.Unmodeled = sortedOrNil(r.Unknown), sortedOrNil(r.Unmodeled)
	NormalizeForgeRule(&r)
	if r.Targets == nil {
		r.Targets = []string{}
	}
	r.RequiredStatusChecks, r.BypassActors = neverNil(r.RequiredStatusChecks), neverNil(r.BypassActors)
	return r
}

func neverNil[T any](list *[]T) *[]T {
	if list != nil && *list == nil {
		return &[]T{}
	}
	return list
}

// sortedOrNil is for lists where nil and empty mean the same.
func sortedOrNil(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	return slices.Sorted(slices.Values(list))
}

func canonicalOpaque(fields []ForgeOpaqueField) []ForgeOpaqueField {
	out := append([]ForgeOpaqueField{}, fields...)
	slices.SortFunc(out, func(a, b ForgeOpaqueField) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Value, b.Value))
	})
	return out
}

func canonicalLiveRule(l ForgeLiveRule) ForgeLiveRule {
	l.Rule, l.Opaque, l.Lossy = canonicalRule(l.Rule), canonicalOpaque(l.Opaque), sortedOrNil(l.Lossy)
	return l
}

func canonicalLiveState(s ForgeLiveState) ForgeLiveState {
	s.Settings, s.OpaqueSettings = canonicalSettings(s.Settings), canonicalOpaque(s.OpaqueSettings)
	s.Unknown = sortedOrNil(s.Unknown)
	rules := make([]ForgeLiveRule, len(s.Rules))
	for i, l := range s.Rules {
		rules[i] = canonicalLiveRule(l)
	}
	slices.SortFunc(rules, func(a, b ForgeLiveRule) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Rule.Name, b.Rule.Name))
	})
	s.Rules = rules
	return s
}
