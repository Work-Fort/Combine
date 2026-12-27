package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ForgeKind is the kind the GitHub adapter reports.
const ForgeKind = domain.ForgeProviderGitHub

const (
	forgePerPage   = 100
	forgeMaxPages  = 10
	etagCacheLimit = 2048
)

// TokenSource returns the token for a repository's owner. An empty token
// makes anonymous requests.
type TokenSource func(ctx context.Context, repo domain.ForgeRepoRef) (string, error)

// Forge is the GitHub adapter of domain.Forge. Phase 1 only reads: repository
// settings from GET /repos/{owner}/{repo}, branch rules from rulesets, and required
// checks also from the older branch protection.
type Forge struct {
	client *Client
	tokens TokenSource
	// dispatchWait is the pause between lookups of a started workflow run.
	dispatchWait time.Duration

	mu    sync.Mutex
	etags map[string]cachedBody
}

type cachedBody struct {
	etag string
	body json.RawMessage
}

var _ domain.Forge = (*Forge)(nil)

// NewForge returns a GitHub forge adapter using client and tokens.
func NewForge(client *Client, tokens TokenSource) *Forge {
	return &Forge{client: client, tokens: tokens, dispatchWait: dispatchLookupWait, etags: make(map[string]cachedBody)}
}

// Kind implements domain.Forge.
func (f *Forge) Kind() string { return ForgeKind }

// Capabilities implements domain.Forge.
func (f *Forge) Capabilities() domain.ForgeCapabilities {
	return domain.ForgeCapabilities{
		ReadSettings:     true,
		ReadBranchRules:  true,
		CreateRepo:       true,
		SettingFields:    slices.Clone(domain.ForgeRepoSettingFields),
		BranchRuleFields: slices.Clone(domain.ForgeBranchRuleFields),
	}
}

// ApplySettings is not supported before Phase 2.
func (f *Forge) ApplySettings(context.Context, domain.ForgeRepoRef, domain.ForgeRepoSettings) error {
	return domain.Unsupported(ForgeKind, "writing repository settings (Phase 2)")
}

// ApplyBranchRules is not supported before Phase 2.
func (f *Forge) ApplyBranchRules(context.Context, domain.ForgeRepoRef, []domain.ForgeBranchRule) error {
	return domain.Unsupported(ForgeKind, "writing branch rules (Phase 2)")
}

// permAdministrationWrite is the token permission creating an organization
// repository needs.
const permAdministrationWrite = "administration:write"

type ghCreatedRepo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

// CreateRepo implements domain.Forge. It creates an organization repository
// with POST /orgs/{owner}/repos, or one of the token's own account with
// POST /user/repos.
func (f *Forge) CreateRepo(ctx context.Context, req domain.ForgeCreateRepoRequest) (*domain.ForgeCreatedRepo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	token, err := f.token(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"name":        req.Ref.Name,
		"description": req.Description,
		"private":     req.Private,
		"auto_init":   req.AutoInit,
	}
	if req.Visibility != "" {
		body["private"] = req.Visibility != domain.ForgePublic
	}
	var created ghCreatedRepo
	path := "/orgs/" + url.PathEscape(req.Ref.Owner) + "/repos"
	switch {
	case req.OwnAccount && req.Visibility == domain.ForgeInternal:
		return nil, domain.Unsupported(ForgeKind, "an internal repository outside of an organization")
	case req.OwnAccount:
		path = "/user/repos"
	case req.Visibility != "":
		body["visibility"] = string(req.Visibility)
	}
	if _, err := f.client.Post(ctx, Request{Path: path, Token: token, Body: body}, &created); err != nil {
		return nil, createRepoError(err, req.Ref)
	}
	out := &domain.ForgeCreatedRepo{
		Ref:           req.Ref,
		CloneURL:      created.CloneURL,
		HTMLURL:       created.HTMLURL,
		DefaultBranch: created.DefaultBranch,
		Private:       created.Private,
	}
	if created.ID != 0 {
		out.ID = strconv.FormatInt(created.ID, 10)
	}
	if created.Owner.Login != "" && created.Name != "" {
		out.Ref = domain.ForgeRepoRef{Host: req.Ref.Host, Owner: created.Owner.Login, Name: created.Name}
	}
	return out, nil
}

// createRepoError maps GitHub statuses of a repository creation to the forge
// port's errors.
func createRepoError(err error, ref domain.ForgeRepoRef) error {
	var status *StatusError
	if !errors.As(err, &status) {
		return err
	}
	switch status.Status {
	case http.StatusConflict:
		return fmt.Errorf("%w: %s: %w", domain.ErrForgeRepoExists, ref, err)
	case http.StatusUnprocessableEntity:
		if strings.Contains(strings.ToLower(status.Message), "already exists") {
			return fmt.Errorf("%w: %s: %w", domain.ErrForgeRepoExists, ref, err)
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return &domain.ForgePermissionError{Permission: permAdministrationWrite, Message: status.Message}
	case http.StatusNotFound:
		return fmt.Errorf("%w: organization %s (if it exists, the upstream token may not see it): %w", domain.ErrForgeRepoNotFound, ref.Owner, err)
	}
	return err
}

// get fetches path conditionally, reusing the cached body on 304.
func (f *Forge) get(ctx context.Context, repo domain.ForgeRepoRef, path string, query url.Values, out any) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	token := ""
	if f.tokens != nil {
		var err error
		if token, err = f.tokens(ctx, repo); err != nil {
			return nil, err
		}
	}
	tokenSum := sha256.Sum256([]byte(token))
	key := string(tokenSum[:]) + path + "?" + query.Encode()

	f.mu.Lock()
	cached, ok := f.etags[key]
	f.mu.Unlock()
	req := Request{Path: path, Query: query, Token: token}
	if ok {
		req.ETag = cached.etag
	}

	var raw json.RawMessage
	resp, err := f.client.Get(ctx, req, &raw)
	if err != nil {
		return nil, forgeError(err)
	}
	if resp.NotModified {
		if !ok {
			return nil, errors.New("GitHub answered 304 to an unconditional request")
		}
		raw = cached.body
	} else if resp.ETag != "" {
		f.mu.Lock()
		if len(f.etags) >= etagCacheLimit {
			clear(f.etags)
		}
		f.etags[key] = cachedBody{etag: resp.ETag, body: raw}
		f.mu.Unlock()
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("decode GitHub API response: %w", err)
	}
	return resp, nil
}

// forgeError maps GitHub statuses to the forge port's errors.
func forgeError(err error) error {
	var status *StatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %w", domain.ErrForgeRepoNotFound, err)
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: %w", domain.ErrForgeAccessDenied, err)
		}
	}
	return err
}

func repoPath(repo domain.ForgeRepoRef) string {
	return "/repos/" + url.PathEscape(repo.Owner) + "/" + url.PathEscape(repo.Name)
}

type ghRepo struct {
	DefaultBranch       string    `json:"default_branch"`
	Description         *string   `json:"description"`
	Homepage            *string   `json:"homepage"`
	Topics              *[]string `json:"topics"`
	AllowMergeCommit    *bool     `json:"allow_merge_commit"`
	AllowSquashMerge    *bool     `json:"allow_squash_merge"`
	AllowRebaseMerge    *bool     `json:"allow_rebase_merge"`
	DeleteBranchOnMerge *bool     `json:"delete_branch_on_merge"`
}

type ghRepoInfo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
	Private       bool   `json:"private"`
	Visibility    string `json:"visibility"`
	DefaultBranch string `json:"default_branch"`
	Permissions   struct {
		Push bool `json:"push"`
	} `json:"permissions"`
	CreatedAt time.Time `json:"created_at"`
	// Parent is what it was forked from, and Source the origin of the whole network.
	Parent *ghForkedFrom `json:"parent"`
	Source *ghForkedFrom `json:"source"`
}

type ghForkedFrom struct {
	ID int64 `json:"id"`
}

// GetRepo implements domain.Forge.
func (f *Forge) GetRepo(ctx context.Context, repo domain.ForgeRepoRef) (*domain.ForgeRepoInfo, error) {
	var r ghRepoInfo
	if _, err := f.get(ctx, repo, repoPath(repo), nil, &r); err != nil {
		return nil, err
	}
	return r.info(repo)
}

// GetRepoByID implements domain.Forge.
func (f *Forge) GetRepoByID(ctx context.Context, host, id string) (*domain.ForgeRepoInfo, error) {
	if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 {
		return nil, fmt.Errorf("%w: not an ID of GitHub", domain.ErrForgeRepoNotFound)
	}
	ref := domain.ForgeRepoRef{Host: host}
	var r ghRepoInfo
	if _, err := f.get(ctx, ref, "/repositories/"+id, nil, &r); err != nil {
		return nil, err
	}
	if strconv.FormatInt(r.ID, 10) != id || r.Owner.Login == "" || r.Name == "" {
		return nil, errors.New("GitHub answered with another repository")
	}
	return r.info(ref)
}

func (r ghRepoInfo) info(repo domain.ForgeRepoRef) (*domain.ForgeRepoInfo, error) {
	if r.ID == 0 {
		return nil, errors.New("GitHub answered without the ID of the repository")
	}
	out := &domain.ForgeRepoInfo{ID: strconv.FormatInt(r.ID, 10), Ref: repo, Visibility: domain.ForgePublic, DefaultBranch: r.DefaultBranch, CanPush: r.Permissions.Push, CreatedAt: r.CreatedAt}
	if r.Owner.Login != "" && r.Name != "" {
		out.Ref.Owner, out.Ref.Name = r.Owner.Login, r.Name
	}
	for _, of := range []*ghForkedFrom{r.Parent, r.Source} {
		if of == nil || of.ID == 0 {
			continue
		}
		if id := strconv.FormatInt(of.ID, 10); !slices.Contains(out.ForkOf, id) {
			out.ForkOf = append(out.ForkOf, id)
		}
	}
	switch {
	case r.Visibility == "internal":
		out.Visibility = domain.ForgeInternal
	case r.Private:
		out.Visibility = domain.ForgePrivate
	}
	return out, nil
}

// GetAccount implements domain.Forge. GitHub refuses it for the tokens of apps.
func (f *Forge) GetAccount(ctx context.Context, repo domain.ForgeRepoRef) (*domain.ForgeAccount, error) {
	var u struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if _, err := f.get(ctx, repo, "/user", nil, &u); err != nil {
		return nil, err
	}
	if u.ID == 0 || u.Login == "" {
		return nil, errors.New("GitHub answered without the account of the token")
	}
	return &domain.ForgeAccount{ID: strconv.FormatInt(u.ID, 10), Login: u.Login}, nil
}

// GetRepoSettings implements domain.Forge. GitHub only shows the merge
// settings to tokens that may administer the repository; without them those
// fields are unknown.
func (f *Forge) GetRepoSettings(ctx context.Context, repo domain.ForgeRepoRef) (*domain.ForgeRepoSettings, error) {
	var r ghRepo
	if _, err := f.get(ctx, repo, repoPath(repo), nil, &r); err != nil {
		return nil, err
	}
	s := &domain.ForgeRepoSettings{
		Description: ptr(deref(r.Description)),
		Homepage:    ptr(deref(r.Homepage)),
	}
	if r.DefaultBranch != "" {
		s.DefaultBranch = ptr(r.DefaultBranch)
	} else {
		s.Unknown = append(s.Unknown, domain.ForgeFieldDefaultBranch)
	}
	if r.Topics != nil {
		s.Topics = ptr(slices.Clone(*r.Topics))
	} else {
		s.Unknown = append(s.Unknown, domain.ForgeFieldTopics)
	}
	if r.AllowMergeCommit != nil && r.AllowSquashMerge != nil && r.AllowRebaseMerge != nil {
		methods := []domain.MergeMethod{}
		for m, on := range map[domain.MergeMethod]bool{
			domain.MergeMethodMerge: *r.AllowMergeCommit, domain.MergeMethodSquash: *r.AllowSquashMerge, domain.MergeMethodRebase: *r.AllowRebaseMerge,
		} {
			if on {
				methods = append(methods, m)
			}
		}
		s.MergeMethods = &methods
	} else {
		s.Unknown = append(s.Unknown, domain.ForgeFieldMergeMethods)
	}
	if r.DeleteBranchOnMerge != nil {
		s.DeleteBranchOnMerge = ptr(*r.DeleteBranchOnMerge)
	} else {
		s.Unknown = append(s.Unknown, domain.ForgeFieldDeleteBranchOnMerge)
	}
	domain.NormalizeForgeSettings(s)
	return s, nil
}

type ghRulesetSummary struct {
	ID          int64  `json:"id"`
	Target      string `json:"target"`
	Enforcement string `json:"enforcement"`
}

type ghRuleset struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Target       string `json:"target"`
	Enforcement  string `json:"enforcement"`
	BypassActors *[]struct {
		ActorID    *int64 `json:"actor_id"`
		ActorType  string `json:"actor_type"`
		BypassMode string `json:"bypass_mode"`
	} `json:"bypass_actors"`
	Conditions struct {
		RefName struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
		} `json:"ref_name"`
	} `json:"conditions"`
	Rules []struct {
		Type       string          `json:"type"`
		Parameters json.RawMessage `json:"parameters"`
	} `json:"rules"`
}

// ListBranchRules implements domain.Forge. It maps the active branch rulesets
// that apply to the repository, including those of its organization. GitHub
// only shows bypass actors to tokens that may administer the rulesets; without
// them, they are unknown.
func (f *Forge) ListBranchRules(ctx context.Context, repo domain.ForgeRepoRef) ([]domain.ForgeBranchRule, error) {
	var ids []int64
	for page := 1; ; page++ {
		if page > forgeMaxPages {
			return nil, fmt.Errorf("repository %s has more than %d rulesets", repo, forgePerPage*forgeMaxPages)
		}
		var list []ghRulesetSummary
		q := url.Values{"per_page": {strconv.Itoa(forgePerPage)}, "page": {strconv.Itoa(page)}, "includes_parents": {"true"}}
		resp, err := f.get(ctx, repo, repoPath(repo)+"/rulesets", q, &list)
		if err != nil {
			return nil, err
		}
		for _, rs := range list {
			if (rs.Target == "" || rs.Target == "branch") && rs.Enforcement == "active" {
				ids = append(ids, rs.ID)
			}
		}
		if !resp.HasNext {
			break
		}
	}

	rules := []domain.ForgeBranchRule{}
	for _, id := range ids {
		var rs ghRuleset
		if _, err := f.get(ctx, repo, repoPath(repo)+"/rulesets/"+strconv.FormatInt(id, 10), nil, &rs); err != nil {
			return nil, err
		}
		rule, err := mapRuleset(&rs)
		if err != nil {
			return nil, fmt.Errorf("ruleset %d: %w", id, err)
		}
		rules = append(rules, rule)
	}
	domain.NormalizeForgeRules(rules)
	return rules, nil
}

// What GitHub says with a 404 about a branch without protection. Any other 404 can also
// mean that the token may not see it.
const (
	branchNotProtected = "Branch not protected"
	branchNotFound     = "Branch not found"
)

type ghBranchProtection struct {
	RequiredStatusChecks *struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
		} `json:"checks"`
	} `json:"required_status_checks"`
}

// BranchProtectionChecks implements domain.Forge. It reads the older branch protection,
// which only tokens with the permission "Administration: read" may do.
func (f *Forge) BranchProtectionChecks(ctx context.Context, repo domain.ForgeRepoRef, branch string) ([]string, error) {
	var p ghBranchProtection
	if _, err := f.get(ctx, repo, repoPath(repo)+"/branches/"+url.PathEscape(branch)+"/protection", nil, &p); err != nil {
		var status *StatusError
		if errors.As(err, &status) && status.Status == http.StatusNotFound {
			if status.Message == branchNotProtected || status.Message == branchNotFound {
				return []string{}, nil
			}
			return nil, fmt.Errorf("%w: the branch protection is hidden or missing: %w", domain.ErrForgeAccessDenied, err)
		}
		return nil, err
	}
	checks := []string{}
	if required := p.RequiredStatusChecks; required != nil {
		checks = append(checks, required.Contexts...)
		for _, c := range required.Checks {
			checks = append(checks, c.Context)
		}
	}
	slices.Sort(checks)
	return slices.Compact(checks), nil
}

var actorTypes = map[string]string{
	"Integration":       domain.ForgeActorApp,
	"User":              domain.ForgeActorUser,
	"Team":              domain.ForgeActorTeam,
	"RepositoryRole":    domain.ForgeActorRole,
	"OrganizationAdmin": domain.ForgeActorOrgAdmin,
	"DeployKey":         domain.ForgeActorDeployKey,
}

func mapRuleset(rs *ghRuleset) (domain.ForgeBranchRule, error) {
	r := domain.ForgeBranchRule{
		Name:                 rs.Name,
		Targets:              []string{},
		RequirePullRequest:   ptr(false),
		RequiredApprovals:    ptr(0),
		RequiredStatusChecks: ptr([]string{}),
		BlockForcePush:       ptr(false),
		BlockDeletion:        ptr(false),
		LinearHistory:        ptr(false),
	}
	for _, inc := range rs.Conditions.RefName.Include {
		r.Targets = append(r.Targets, strings.TrimPrefix(inc, "refs/heads/"))
	}
	for _, exc := range rs.Conditions.RefName.Exclude {
		r.Targets = append(r.Targets, "!"+strings.TrimPrefix(exc, "refs/heads/"))
	}

	if rs.BypassActors == nil {
		r.Unknown = append(r.Unknown, domain.ForgeRuleBypassActors)
	} else {
		actors := []domain.ForgeBypassActor{}
		for _, a := range *rs.BypassActors {
			typ, ok := actorTypes[a.ActorType]
			if !ok {
				typ = "github:" + a.ActorType
			}
			id := ""
			if a.ActorID != nil && typ != domain.ForgeActorOrgAdmin {
				id = strconv.FormatInt(*a.ActorID, 10)
			}
			actors = append(actors, domain.ForgeBypassActor{Type: typ, ID: id, Mode: a.BypassMode})
		}
		r.BypassActors = &actors
	}

	for _, rule := range rs.Rules {
		switch rule.Type {
		case "pull_request":
			var p struct {
				RequiredApprovingReviewCount int `json:"required_approving_review_count"`
			}
			if err := decodeParams(rule.Parameters, &p); err != nil {
				return r, err
			}
			r.RequirePullRequest, r.RequiredApprovals = ptr(true), ptr(p.RequiredApprovingReviewCount)
		case "required_status_checks":
			var p struct {
				RequiredStatusChecks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
			}
			if err := decodeParams(rule.Parameters, &p); err != nil {
				return r, err
			}
			checks := []string{}
			for _, c := range p.RequiredStatusChecks {
				checks = append(checks, c.Context)
			}
			r.RequiredStatusChecks = &checks
		case "non_fast_forward":
			r.BlockForcePush = ptr(true)
		case "deletion":
			r.BlockDeletion = ptr(true)
		case "required_linear_history":
			r.LinearHistory = ptr(true)
		default:
			r.Unmodeled = append(r.Unmodeled, ForgeKind+":"+rule.Type)
		}
	}
	return r, nil
}

func decodeParams(raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode rule parameters: %w", err)
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
