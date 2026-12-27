// Package fake is an in-memory domain.Forge for tests. Unlike the Phase 1
// adapters it also supports writes, so the conformance suite covers them.
package fake

import (
	"context"
	"encoding/json"
	"slices"
	"sync"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Kind is the forge kind the fake reports.
const Kind = "fake"

// Forge is an in-memory forge. It is safe for concurrent use.
type Forge struct {
	mu    sync.Mutex
	caps  domain.ForgeCapabilities
	repos map[domain.ForgeRepoRef]*repoState
	// hideBypass makes the forge behave like a token without admin rights.
	hideBypass bool
	calls      int
	// checksGate, when set, holds ListChecks until it is closed.
	checksGate  chan struct{}
	checksCalls int
	// createErr, when set, is returned by CreateRepo.
	createErr error
	created   []domain.ForgeCreateRepoRequest
}

type repoState struct {
	settings domain.ForgeRepoSettings
	rules    []domain.ForgeBranchRule
	ci       *ciState
	pr       *prState
	issue    *issueState
}

// Option configures a Forge.
type Option func(*Forge)

// WithCapabilities replaces the default full capabilities.
func WithCapabilities(c domain.ForgeCapabilities) Option {
	return func(f *Forge) { f.caps = c }
}

// WithoutBypassVisibility makes bypass actors unknown, as for a token without
// admin rights.
func WithoutBypassVisibility() Option {
	return func(f *Forge) { f.hideBypass = true }
}

// WithCreateError makes CreateRepo fail with err.
func WithCreateError(err error) Option {
	return func(f *Forge) { f.createErr = err }
}

// New returns an empty forge supporting every operation and field.
func New(opts ...Option) *Forge {
	f := &Forge{
		caps: domain.ForgeCapabilities{
			ReadSettings: true, WriteSettings: true, ReadBranchRules: true, WriteBranchRules: true, CreateRepo: true,
			SettingFields:    slices.Clone(domain.ForgeRepoSettingFields),
			BranchRuleFields: slices.Clone(domain.ForgeBranchRuleFields),
		},
		repos: make(map[domain.ForgeRepoRef]*repoState),
	}
	for _, o := range opts {
		o(f)
	}
	return f
}

// Put sets the state of a repository, creating it if needed.
func (f *Forge) Put(ref domain.ForgeRepoRef, settings domain.ForgeRepoSettings, rules []domain.ForgeBranchRule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[ref] = &repoState{settings: clone(settings), rules: clone(rules)}
}

// Created returns the requests of the repositories CreateRepo created.
func (f *Forge) Created() []domain.ForgeCreateRepoRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.created)
}

// Calls returns how many port methods were called.
func (f *Forge) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// Kind implements domain.Forge.
func (f *Forge) Kind() string { return Kind }

// Capabilities implements domain.Forge.
func (f *Forge) Capabilities() domain.ForgeCapabilities {
	c := f.caps
	c.SettingFields = slices.Clone(c.SettingFields)
	c.BranchRuleFields = slices.Clone(c.BranchRuleFields)
	return c
}

func (f *Forge) enter(ctx context.Context, ref domain.ForgeRepoRef, allowed bool, feature string) (*repoState, error) {
	f.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !allowed {
		return nil, domain.Unsupported(Kind, feature)
	}
	st := f.repos[ref]
	if st == nil {
		return nil, domain.ErrForgeRepoNotFound
	}
	return st, nil
}

// GetRepo implements domain.Forge.
func (f *Forge) GetRepo(ctx context.Context, ref domain.ForgeRepoRef) (*domain.ForgeRepoInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, true, "")
	if err != nil {
		return nil, err
	}
	info := &domain.ForgeRepoInfo{ID: "fake:" + ref.String(), Ref: ref, Visibility: domain.ForgePublic, CanPush: !f.hideBypass}
	if st.settings.DefaultBranch != nil {
		info.DefaultBranch = *st.settings.DefaultBranch
	}
	return info, nil
}

// GetAccount implements domain.Forge.
func (f *Forge) GetAccount(ctx context.Context, _ domain.ForgeRepoRef) (*domain.ForgeAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &domain.ForgeAccount{ID: "fake:account", Login: "fake-user"}, nil
}

// GetRepoSettings implements domain.Forge.
func (f *Forge) GetRepoSettings(ctx context.Context, ref domain.ForgeRepoRef) (*domain.ForgeRepoSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.ReadSettings, "reading repository settings")
	if err != nil {
		return nil, err
	}
	s := clone(st.settings)
	return &s, nil
}

// ListBranchRules implements domain.Forge.
func (f *Forge) ListBranchRules(ctx context.Context, ref domain.ForgeRepoRef) ([]domain.ForgeBranchRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.ReadBranchRules, "reading branch rules")
	if err != nil {
		return nil, err
	}
	rules := clone(st.rules)
	if f.hideBypass {
		for i := range rules {
			rules[i].BypassActors = nil
			rules[i].Unknown = append(rules[i].Unknown, domain.ForgeRuleBypassActors)
		}
	}
	domain.NormalizeForgeRules(rules)
	if rules == nil {
		rules = []domain.ForgeBranchRule{}
	}
	return rules, nil
}

// ApplySettings implements domain.Forge.
func (f *Forge) ApplySettings(ctx context.Context, ref domain.ForgeRepoRef, s domain.ForgeRepoSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.WriteSettings, "writing repository settings")
	if err != nil {
		return err
	}
	set := func(name string, isSet bool) error {
		if isSet && !slices.Contains(f.caps.SettingFields, name) {
			return domain.Unsupported(Kind, "setting "+name)
		}
		return nil
	}
	for name, isSet := range map[string]bool{
		domain.ForgeFieldDefaultBranch: s.DefaultBranch != nil, domain.ForgeFieldDescription: s.Description != nil,
		domain.ForgeFieldHomepage: s.Homepage != nil, domain.ForgeFieldTopics: s.Topics != nil,
		domain.ForgeFieldMergeMethods: s.MergeMethods != nil, domain.ForgeFieldDeleteBranchOnMerge: s.DeleteBranchOnMerge != nil,
	} {
		if err := set(name, isSet); err != nil {
			return err
		}
	}
	s = clone(s)
	cur := &st.settings
	cur.DefaultBranch = or(s.DefaultBranch, cur.DefaultBranch)
	cur.Description = or(s.Description, cur.Description)
	cur.Homepage = or(s.Homepage, cur.Homepage)
	cur.Topics = or(s.Topics, cur.Topics)
	cur.MergeMethods = or(s.MergeMethods, cur.MergeMethods)
	cur.DeleteBranchOnMerge = or(s.DeleteBranchOnMerge, cur.DeleteBranchOnMerge)
	return nil
}

// ApplyBranchRules implements domain.Forge.
func (f *Forge) ApplyBranchRules(ctx context.Context, ref domain.ForgeRepoRef, rules []domain.ForgeBranchRule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.WriteBranchRules, "writing branch rules")
	if err != nil {
		return err
	}
	for _, r := range rules {
		set := map[string]bool{
			domain.ForgeRuleTargets: true, domain.ForgeRuleRequirePullRequest: r.RequirePullRequest != nil,
			domain.ForgeRuleRequiredApprovals: r.RequiredApprovals != nil, domain.ForgeRuleRequiredStatusChecks: r.RequiredStatusChecks != nil,
			domain.ForgeRuleBlockForcePush: r.BlockForcePush != nil, domain.ForgeRuleBlockDeletion: r.BlockDeletion != nil,
			domain.ForgeRuleLinearHistory: r.LinearHistory != nil, domain.ForgeRuleBypassActors: r.BypassActors != nil,
		}
		for name, isSet := range set {
			if isSet && !slices.Contains(f.caps.BranchRuleFields, name) {
				return domain.Unsupported(Kind, "branch rule field "+name)
			}
		}
	}
	st.rules = clone(rules)
	return nil
}

// CreateRepo implements domain.Forge. The new repository is empty, with only
// its description set.
func (f *Forge) CreateRepo(ctx context.Context, req domain.ForgeCreateRepoRequest) (*domain.ForgeCreatedRepo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !f.caps.CreateRepo {
		return nil, domain.Unsupported(Kind, "creating repositories")
	}
	if f.createErr != nil {
		return nil, f.createErr
	}
	if _, ok := f.repos[req.Ref]; ok {
		return nil, domain.ErrForgeRepoExists
	}
	desc := req.Description
	f.repos[req.Ref] = &repoState{settings: domain.ForgeRepoSettings{Description: &desc}}
	f.created = append(f.created, req)
	base := "https://" + req.Ref.Host + "/" + req.Ref.Owner + "/" + req.Ref.Name
	return &domain.ForgeCreatedRepo{Ref: req.Ref, CloneURL: base + ".git", HTMLURL: base, Private: req.Private}, nil
}

func or[T any](a, b *T) *T {
	if a != nil {
		return a
	}
	return b
}

// clone deep-copies v through JSON, which every forge model supports.
func clone[T any](v T) T {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		panic(err)
	}
	return out
}
