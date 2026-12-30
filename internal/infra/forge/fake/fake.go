// Package fake is an in-memory domain.Forge for tests. Unlike the Phase 1
// adapters it also supports writes, so the conformance suite covers them.
package fake

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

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
	// accounts, when set, are the accounts by token. Calls need one of them.
	accounts map[string]domain.ForgeAccount
	// onCreate, when set, decides whether CreateRepo creates and what it returns.
	onCreate func(create func()) error
	// creators are the tokens that created something.
	creators []string
	// readers are the tokens that repositories were read with, by their ID.
	readers map[string][]string
}

type repoState struct {
	info     domain.ForgeRepoInfo
	settings domain.ForgeRepoSettings
	rules    []domain.ForgeBranchRule
	// apply is set once the repository is used through the apply port.
	apply *applyState
	// protection has the checks that branches require besides the rules, by branch.
	protection map[string][]string
	// protectionErr, when set, is returned by BranchProtectionChecks.
	protectionErr error
	ci            *ciState
	pr            *prState
	issue         *issueState
}

// Option configures a Forge.
type Option func(*Forge)

// WithCapabilities replaces the default full capabilities.
func WithCapabilities(c domain.ForgeCapabilities) Option {
	return func(f *Forge) { f.caps = c }
}

// WithoutBypassVisibility makes bypass actors unknown and the branch protection
// unreadable, as for a token without admin rights.
func WithoutBypassVisibility() Option {
	return func(f *Forge) { f.hideBypass = true }
}

// WithCreateError makes CreateRepo fail with err.
func WithCreateError(err error) Option {
	return func(f *Forge) { f.createErr = err }
}

// WithAccounts makes every call about repositories and accounts need one of these
// tokens, in the context as domain.WithForgeToken puts it there.
func WithAccounts(byToken map[string]domain.ForgeAccount) Option {
	return func(f *Forge) { f.accounts = byToken }
}

// New returns an empty forge supporting every operation and field.
func New(opts ...Option) *Forge {
	f := &Forge{
		caps: domain.ForgeCapabilities{
			ReadSettings: true, WriteSettings: true, ReadBranchRules: true, WriteBranchRules: true, CreateRepo: true,
			SettingFields:    slices.Clone(domain.ForgeRepoSettingFields),
			BranchRuleFields: slices.Clone(domain.ForgeBranchRuleFields),
		},
		repos: make(map[domain.ForgeRepoRef]*repoState), readers: map[string][]string{},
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
	f.repos[ref] = &repoState{info: newInfo(ref, domain.ForgePublic), settings: clone(settings), rules: clone(rules)}
}

func newInfo(ref domain.ForgeRepoRef, v domain.ForgeVisibility) domain.ForgeRepoInfo {
	return domain.ForgeRepoInfo{ID: "fake:" + ref.String(), Ref: ref, Visibility: v, CanPush: true, CreatedAt: time.Now()}
}

// Change changes what the forge says about a repository, its name and owner
// included. The ID stays.
func (f *Forge) Change(ref domain.ForgeRepoRef, change func(*domain.ForgeRepoInfo)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	id, before := st.info.ID, ref.Owner+"/"+ref.Name
	change(&st.info)
	st.info.ID = id
	for _, pr := range f.allPRs() {
		if pr.HeadRepo == before {
			pr.HeadRepo = st.info.Ref.Owner + "/" + st.info.Ref.Name
		}
	}
	delete(f.repos, ref)
	f.repos[st.info.Ref] = st
}

// SetID gives a repository another ID.
func (f *Forge) SetID(ref domain.ForgeRepoRef, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[ref].info.ID = id
}

// Readers returns the token of each time that the repository with an ID was read, which
// is empty for somebody who isn't signed in.
func (f *Forge) Readers(id string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.readers[id])
}

// Remove deletes a repository.
func (f *Forge) Remove(ref domain.ForgeRepoRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.repos, ref)
}

// SetAccounts replaces the accounts of WithAccounts.
func (f *Forge) SetAccounts(byToken map[string]domain.ForgeAccount) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = byToken
}

// OnCreate lets answer decide about each CreateRepo: whether it creates, by calling
// create, and what error it returns. Nil undoes it.
func (f *Forge) OnCreate(answer func(create func()) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.onCreate = answer
}

// Creators returns the token of each CreateRepo that created something.
func (f *Forge) Creators() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.creators)
}

// account checks the token of the call. Callers hold mu.
func (f *Forge) account(ctx context.Context) (domain.ForgeAccount, string, error) {
	if f.accounts == nil {
		return domain.ForgeAccount{ID: "fake:1", Login: "somebody"}, "", nil
	}
	token, _ := domain.ForgeTokenFrom(ctx)
	a, ok := f.accounts[token]
	if !ok {
		return a, token, &domain.ForgeRefusedError{Forge: Kind, Reason: domain.ForgeRefusedToken}
	}
	return a, token, nil
}

// GetAccount implements domain.Forge.
func (f *Forge) GetAccount(ctx context.Context, _ domain.ForgeRepoRef) (*domain.ForgeAccount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, _, err := f.account(ctx)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// GetRepoByID implements domain.Forge.
func (f *Forge) GetRepoByID(ctx context.Context, host, id string) (*domain.ForgeRepoInfo, error) {
	f.mu.Lock()
	ref := domain.ForgeRepoRef{}
	for r, st := range f.repos {
		if st.info.ID == id && r.Host == host {
			ref = r
		}
	}
	f.mu.Unlock()
	return f.GetRepo(ctx, ref)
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
	token, terr := domain.ForgeTokenFrom(ctx)
	anonymous := f.accounts != nil && terr != nil
	if anonymous && st.info.Visibility != domain.ForgePublic {
		return nil, domain.ErrForgeRepoNotFound
	}
	if !anonymous {
		if _, _, err := f.account(ctx); err != nil {
			return nil, err
		}
	}
	f.readers[st.info.ID] = append(f.readers[st.info.ID], token)
	info := new(domain.ForgeRepoInfo)
	*info = st.info
	info.CanPush = info.CanPush && !anonymous
	info.ForkOf = slices.Clone(st.info.ForkOf)
	info.CanPush = info.CanPush && !f.hideBypass
	if st.settings.DefaultBranch != nil {
		info.DefaultBranch = *st.settings.DefaultBranch
	}
	return info, nil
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

// ProtectBranch sets the checks that a branch requires besides the branch rules.
func (f *Forge) ProtectBranch(ref domain.ForgeRepoRef, branch string, checks ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.repos[ref]
	if st.protection == nil {
		st.protection = map[string][]string{}
	}
	st.protection[branch] = slices.Clone(checks)
}

// SetProtectionError makes BranchProtectionChecks of a repository fail with err.
func (f *Forge) SetProtectionError(ref domain.ForgeRepoRef, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[ref].protectionErr = err
}

// BranchProtectionChecks implements domain.Forge.
func (f *Forge) BranchProtectionChecks(ctx context.Context, ref domain.ForgeRepoRef, branch string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.enter(ctx, ref, f.caps.ReadBranchRules, "reading branch protection")
	if err != nil {
		return nil, err
	}
	if st.protectionErr != nil {
		return nil, st.protectionErr
	}
	if f.hideBypass {
		return nil, domain.ErrForgeAccessDenied
	}
	checks := append([]string{}, st.protection[branch]...)
	slices.Sort(checks)
	return slices.Compact(checks), nil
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
	st.rules, st.apply = clone(rules), nil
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
	_, token, err := f.account(ctx)
	if err != nil {
		return nil, err
	}
	desc := req.Description
	visibility := req.Visibility
	switch {
	case visibility != "":
	case req.Private:
		visibility = domain.ForgePrivate
	default:
		visibility = domain.ForgePublic
	}
	st := &repoState{info: newInfo(req.Ref, visibility), settings: domain.ForgeRepoSettings{Description: &desc}}
	create := func() {
		f.repos[req.Ref] = st
		f.created, f.creators = append(f.created, req), append(f.creators, token)
	}
	if f.onCreate != nil {
		if err := f.onCreate(create); err != nil {
			return nil, err
		}
	} else {
		create()
	}
	base := "https://" + req.Ref.Host + "/" + req.Ref.Owner + "/" + req.Ref.Name
	return &domain.ForgeCreatedRepo{ID: st.info.ID, Ref: req.Ref, CloneURL: base + ".git", HTMLURL: base, Private: visibility != domain.ForgePublic}, nil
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
