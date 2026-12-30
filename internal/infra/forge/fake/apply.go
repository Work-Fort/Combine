package fake

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// applyState is what the apply port knows about a repository besides its settings.
type applyState struct {
	opaque  []domain.ForgeOpaqueField
	rules   []domain.ForgeLiveRule
	unknown []string
	nextID  int
	writes  int
	// Faults, by the number of reads or writes that still go well before them.
	readFaults  map[int]error
	writeFaults map[int]writeFault
}

type writeFault struct {
	applied bool
	err     error
}

var _ domain.ForgeSettingsWriter = (*Forge)(nil)

// PutLive sets the state of a repository as the apply port has it, creating the
// repository if needed. IDs of rules must be unique and not start with "new-".
func (f *Forge) PutLive(live domain.ForgeLiveState) {
	ref := live.Upstream.Ref
	f.mu.Lock()
	defer f.mu.Unlock()
	st := &repoState{info: newInfo(ref, domain.ForgePublic)}
	if live.Upstream.RepoID != "" {
		st.info.ID = live.Upstream.RepoID
	}
	f.repos[ref] = st
	st.apply = newApplyState()
	st.setLive(live)
}

func newApplyState() *applyState {
	return &applyState{readFaults: map[int]error{}, writeFaults: map[int]writeFault{}}
}

// setLive takes over everything but the identity.
func (st *repoState) setLive(live domain.ForgeLiveState) {
	live = clone(live)
	st.settings = live.Settings
	st.apply.opaque, st.apply.rules, st.apply.unknown = live.OpaqueSettings, live.Rules, live.Unknown
	st.syncRules()
}

// syncRules makes ListBranchRules show the rules of the apply port.
func (st *repoState) syncRules() {
	st.rules = make([]domain.ForgeBranchRule, len(st.apply.rules))
	for i, l := range st.apply.rules {
		st.rules[i] = clone(l.Rule)
	}
}

// applying returns the state for the apply port. Rules that were set without one are
// the repository's own.
func (st *repoState) applying() *applyState {
	if st.apply == nil {
		st.apply = newApplyState()
		for _, r := range st.rules {
			st.apply.rules = append(st.apply.rules, domain.ForgeLiveRule{ID: st.apply.newID(), Ownership: domain.ForgeRuleRepoOwned, Rule: clone(r)})
		}
	}
	return st.apply
}

func (a *applyState) newID() string {
	a.nextID++
	return "new-" + strconv.Itoa(a.nextID)
}

func (st *repoState) live() domain.ForgeLiveState {
	a := st.applying()
	return clone(domain.ForgeLiveState{
		Upstream: domain.ForgeUpstreamIdentity{Forge: Kind, RepoID: st.info.ID, Ref: st.info.Ref},
		Settings: st.settings, OpaqueSettings: a.opaque, Rules: a.rules, Unknown: a.unknown, FetchedAt: time.Now().UTC(),
	})
}

// ChangeLive changes a repository behind Combine's back. The identity stays; SetID
// changes that.
func (f *Forge) ChangeLive(ref domain.ForgeRepoRef, change func(*domain.ForgeLiveState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	live := st.live()
	change(&live)
	st.setLive(live)
}

// FailRead makes ReadForgeLive fail with err once, after the next n that work.
func (f *Forge) FailRead(ref domain.ForgeRepoRef, n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[ref].applying().readFaults[n] = err
}

// FailWrite makes WriteForgeOperation fail with err once, after the next n that
// work. applied says whether it makes the change nevertheless.
func (f *Forge) FailWrite(ref domain.ForgeRepoRef, n int, applied bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[ref].applying().writeFaults[n] = writeFault{applied: applied, err: err}
}

// Writes returns how often WriteForgeOperation was called for a repository.
func (f *Forge) Writes(ref domain.ForgeRepoRef) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.repos[ref].applying().writes
}

// countDown returns the fault that is due now and moves the others closer.
func countDown[T any](faults map[int]T) (due T, ok bool) {
	due, ok = faults[0]
	next := map[int]T{}
	for n, fault := range faults {
		if n > 0 {
			next[n-1] = fault
		}
	}
	clear(faults)
	for n, fault := range next {
		faults[n] = fault
	}
	return due, ok
}

// ReadForgeLive implements domain.ForgeSettingsWriter.
func (f *Forge) ReadForgeLive(ctx context.Context, ref domain.ForgeRepoRef) (*domain.ForgeLiveState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.ReadSettings && f.caps.ReadBranchRules, "reading settings and branch rules")
	if err != nil {
		return nil, err
	}
	if err, due := countDown(st.applying().readFaults); due {
		return nil, err
	}
	live := st.live()
	if f.hideBypass {
		for i := range live.Rules {
			r := &live.Rules[i].Rule
			r.BypassActors, r.Unknown = nil, append(r.Unknown, domain.ForgeRuleBypassActors)
		}
	}
	return &live, nil
}

func rejected(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrForgeWriteRejected, fmt.Sprintf(format, args...))
}

// WriteForgeOperation implements domain.ForgeSettingsWriter.
func (f *Forge) WriteForgeOperation(ctx context.Context, repo domain.ForgeUpstreamIdentity, op domain.ForgeApplyOperation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	allowed := f.caps.WriteBranchRules
	if op.Kind == domain.ForgeApplyUpdateSettings {
		allowed = f.caps.WriteSettings
	}
	st, err := f.enter(ctx, repo.Ref, allowed, string(op.Kind))
	if err != nil {
		return fmt.Errorf("%w: %w", domain.ErrForgeWriteRejected, err)
	}
	if repo.Forge != Kind || repo.RepoID != st.info.ID {
		return rejected("%s is another repository", repo.Ref)
	}
	st.applying().writes++
	fault, due := countDown(st.apply.writeFaults)
	if due && !fault.applied {
		return fault.err
	}
	if err := st.write(clone(op)); err != nil {
		return err
	}
	st.syncRules()
	return fault.err
}

func (st *repoState) write(op domain.ForgeApplyOperation) error {
	a := st.apply
	switch op.Kind {
	case domain.ForgeApplyUpdateSettings:
		now := clone(st.settings)
		domain.NormalizeForgeSettings(&now)
		if op.Settings == nil || op.BeforeSettings == nil || !reflect.DeepEqual(now, *op.BeforeSettings) {
			return rejected("the settings are not the expected ones")
		}
		s, cur := op.Settings, &st.settings
		cur.DefaultBranch = or(s.DefaultBranch, cur.DefaultBranch)
		cur.Description = or(s.Description, cur.Description)
		cur.Homepage = or(s.Homepage, cur.Homepage)
		cur.Topics = or(s.Topics, cur.Topics)
		cur.MergeMethods = or(s.MergeMethods, cur.MergeMethods)
		cur.DeleteBranchOnMerge = or(s.DeleteBranchOnMerge, cur.DeleteBranchOnMerge)
		return nil
	case domain.ForgeApplyCreateRule:
		if op.Rule == nil || slices.ContainsFunc(a.rules, func(l domain.ForgeLiveRule) bool { return l.Rule.Name == op.Rule.Name }) {
			return rejected("a rule %q exists", op.RuleName)
		}
		off := false
		none := 0
		r := *op.Rule // with the forge's defaults for what isn't set
		r.RequirePullRequest, r.RequiredApprovals = or(r.RequirePullRequest, &off), or(r.RequiredApprovals, &none)
		r.RequiredStatusChecks = or(r.RequiredStatusChecks, &[]string{})
		r.BlockForcePush, r.BlockDeletion, r.LinearHistory = or(r.BlockForcePush, &off), or(r.BlockDeletion, &off), or(r.LinearHistory, &off)
		r.BypassActors = or(r.BypassActors, &[]domain.ForgeBypassActor{})
		a.rules = append(a.rules, clone(domain.ForgeLiveRule{ID: a.newID(), Ownership: domain.ForgeRuleRepoOwned, Version: "1", Rule: r}))
		return nil
	case domain.ForgeApplyUpdateRule, domain.ForgeApplyDeleteRule:
	default:
		return rejected("unknown operation %q", op.Kind)
	}

	i := slices.IndexFunc(a.rules, func(l domain.ForgeLiveRule) bool { return l.ID == op.RuleID })
	if i < 0 || a.rules[i].Ownership != domain.ForgeRuleRepoOwned {
		return rejected("the repository has no rule %s", op.RuleID)
	}
	l := &a.rules[i]
	now := clone(l.Rule)
	domain.NormalizeForgeRule(&now)
	if op.BeforeRule == nil || l.Version != op.BeforeRule.Version || !reflect.DeepEqual(now, op.BeforeRule.Rule) {
		return rejected("rule %s is not the expected one", op.RuleID)
	}
	if op.Kind == domain.ForgeApplyDeleteRule {
		a.rules = slices.Delete(a.rules, i, i+1)
		return nil
	}
	if op.Rule == nil {
		return rejected("no change of rule %s", op.RuleID)
	}
	if op.Rule.Targets != nil {
		l.Rule.Targets = op.Rule.Targets
	}
	l.Rule.RequirePullRequest = or(op.Rule.RequirePullRequest, l.Rule.RequirePullRequest)
	l.Rule.RequiredApprovals = or(op.Rule.RequiredApprovals, l.Rule.RequiredApprovals)
	l.Rule.RequiredStatusChecks = or(op.Rule.RequiredStatusChecks, l.Rule.RequiredStatusChecks)
	l.Rule.BlockForcePush = or(op.Rule.BlockForcePush, l.Rule.BlockForcePush)
	l.Rule.BlockDeletion = or(op.Rule.BlockDeletion, l.Rule.BlockDeletion)
	l.Rule.LinearHistory = or(op.Rule.LinearHistory, l.Rule.LinearHistory)
	l.Rule.BypassActors = or(op.Rule.BypassActors, l.Rule.BypassActors)
	version, _ := strconv.Atoi(l.Version)
	l.Version = strconv.Itoa(version + 1)
	return nil
}
