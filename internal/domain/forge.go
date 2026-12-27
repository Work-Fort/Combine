package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// The forge port describes the settings a code forge (GitHub, Forgejo,
// Bitbucket, ...) keeps about a repository in forge-neutral terms. Adapters map
// them to and from their own API; see docs/2026-12-16-forge-port-design.md.

var (
	// ErrUnsupported is returned when a forge cannot do or express something.
	// It is never silently skipped.
	ErrUnsupported = errors.New("not supported by this forge")

	// ErrForgeRepoNotFound means the forge has no such repository, or hides it.
	ErrForgeRepoNotFound = errors.New("forge repository not found")

	// ErrForgeAccessDenied means the token may not read what was asked for.
	ErrForgeAccessDenied = errors.New("forge access denied")

	// ErrForgeLockout is returned when desired branch rules would lock Combine
	// out of a branch it publishes to.
	ErrForgeLockout = errors.New("branch rule would lock Combine out")

	// ErrInvalidForgeSettings is returned for malformed desired settings.
	ErrInvalidForgeSettings = errors.New("invalid forge settings")

	// ErrForgeDesiredConflict is returned when a desired-settings revision
	// number is already taken.
	ErrForgeDesiredConflict = errors.New("forge desired settings revision conflict")

	// ErrForgeRepoExists is returned when creating a repository whose name
	// the forge already holds.
	ErrForgeRepoExists = errors.New("forge repository already exists")
)

// UnsupportedError names the feature a forge does not support. It matches
// ErrUnsupported with errors.Is.
type UnsupportedError struct {
	Forge   string
	Feature string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%s: %s %s", e.Feature, ErrUnsupported, e.Forge)
}

// Is makes errors.Is(err, ErrUnsupported) true.
func (e *UnsupportedError) Is(target error) bool { return target == ErrUnsupported }

// Unsupported returns an UnsupportedError.
func Unsupported(forge, feature string) error {
	return &UnsupportedError{Forge: forge, Feature: feature}
}

// ForgeRateLimitError means the forge takes no request with this token before
// Until.
type ForgeRateLimitError struct {
	// Forge is the forge's display name, e.g. "GitHub".
	Forge string
	Until time.Time
}

func (e *ForgeRateLimitError) Error() string {
	return e.Forge + " API rate limit: paused until " + e.Until.UTC().Format(time.RFC3339)
}

// ForgeRefusal is why a forge refused a request.
type ForgeRefusal string

// The reasons of a ForgeRefusedError.
const (
	// ForgeRefusedToken means the forge does not accept the token.
	ForgeRefusedToken ForgeRefusal = "unauthorized"
	// ForgeRefusedAccess means the token may not do this.
	ForgeRefusedAccess ForgeRefusal = "forbidden"
	// ForgeRefusedMissing means there is no such object, or it is hidden.
	ForgeRefusedMissing ForgeRefusal = "not_found"
	// ForgeRefusedInvalid means the forge cannot process the request.
	ForgeRefusedInvalid ForgeRefusal = "invalid"
)

// ForgeRefusedError is a forge's refusal of a request. If the forge itself
// failed, the error is a ForgeUnavailableError.
type ForgeRefusedError struct {
	// Forge is the forge's display name, e.g. "GitHub".
	Forge  string
	Reason ForgeRefusal
}

func (e *ForgeRefusedError) Error() string {
	return fmt.Sprintf("%s refused the request: %s", e.Forge, e.Reason)
}

// ForgeRepoRef names a repository on a forge.
type ForgeRepoRef struct {
	// Host is the forge's web host, e.g. github.com.
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (r ForgeRepoRef) String() string { return r.Host + "/" + r.Owner + "/" + r.Name }

// Field names of ForgeRepoSettings, as used in Unknown and in diffs.
const (
	ForgeFieldDefaultBranch       = "default_branch"
	ForgeFieldDescription         = "description"
	ForgeFieldHomepage            = "homepage"
	ForgeFieldTopics              = "topics"
	ForgeFieldMergeMethods        = "merge_methods"
	ForgeFieldDeleteBranchOnMerge = "delete_branch_on_merge"
)

// Field names of ForgeBranchRule, as used in Unknown, capabilities and diffs.
const (
	ForgeRuleTargets              = "targets"
	ForgeRuleRequirePullRequest   = "require_pull_request"
	ForgeRuleRequiredApprovals    = "required_approvals"
	ForgeRuleRequiredStatusChecks = "required_status_checks"
	ForgeRuleBlockForcePush       = "block_force_push"
	ForgeRuleBlockDeletion        = "block_deletion"
	ForgeRuleLinearHistory        = "linear_history"
	ForgeRuleBypassActors         = "bypass_actors"
)

// ForgeBranchRulesField is the name of the whole rule list, in ForgeState.Unknown.
const ForgeBranchRulesField = "branch_rules"

// ForgeRepoSettingFields lists every repository setting field.
var ForgeRepoSettingFields = []string{
	ForgeFieldDefaultBranch, ForgeFieldDescription, ForgeFieldHomepage,
	ForgeFieldTopics, ForgeFieldMergeMethods, ForgeFieldDeleteBranchOnMerge,
}

// ForgeBranchRuleFields lists every branch rule field.
var ForgeBranchRuleFields = []string{
	ForgeRuleTargets, ForgeRuleRequirePullRequest, ForgeRuleRequiredApprovals,
	ForgeRuleRequiredStatusChecks, ForgeRuleBlockForcePush, ForgeRuleBlockDeletion,
	ForgeRuleLinearHistory, ForgeRuleBypassActors,
}

// Branch rule targets with a special meaning. Others are branch name patterns
// (fnmatch style); a leading "!" excludes the matching branches.
const (
	ForgeTargetDefaultBranch = "~DEFAULT_BRANCH"
	ForgeTargetAllBranches   = "~ALL"
)

// ForgeRepoSettings are a repository's settings on its forge. A nil field is
// not known (live state) or not managed (desired state); Unknown lists the
// fields the forge would not show, which are never reported as empty.
type ForgeRepoSettings struct {
	DefaultBranch *string   `json:"default_branch,omitempty"`
	Description   *string   `json:"description,omitempty"`
	Homepage      *string   `json:"homepage,omitempty"`
	Topics        *[]string `json:"topics,omitempty"`
	// MergeMethods are the allowed pull request merge methods: merge,
	// squash and/or rebase.
	MergeMethods        *[]MergeMethod `json:"merge_methods,omitempty"`
	DeleteBranchOnMerge *bool          `json:"delete_branch_on_merge,omitempty"`

	Unknown []string `json:"unknown,omitempty"`
}

// ForgeBypassActor may bypass a branch rule. Type is one of the
// ForgeActor* constants; ID is the forge's ID of the actor (for a role, its
// name or number).
type ForgeBypassActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Mode is "always" (the default) or "pull_request".
	Mode string `json:"mode,omitempty"`
}

// UnmarshalJSON also accepts a numeric id, as YAML files often hold.
func (a *ForgeBypassActor) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type string          `json:"type"`
		ID   json.RawMessage `json:"id"`
		Mode string          `json:"mode"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	*a = ForgeBypassActor{Type: raw.Type, Mode: raw.Mode}
	if len(raw.ID) == 0 || string(raw.ID) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw.ID, &a.ID); err != nil {
		var n json.Number
		if json.Unmarshal(raw.ID, &n) != nil {
			return fmt.Errorf("bypass actor id must be a string or number")
		}
		a.ID = n.String()
	}
	return nil
}

// Bypass actor types.
const (
	ForgeActorApp       = "app"
	ForgeActorUser      = "user"
	ForgeActorTeam      = "team"
	ForgeActorRole      = "role"
	ForgeActorOrgAdmin  = "org_admin"
	ForgeActorDeployKey = "deploy_key"
)

// ForgeActorTypes lists the valid bypass actor types.
var ForgeActorTypes = []string{ForgeActorApp, ForgeActorUser, ForgeActorTeam, ForgeActorRole, ForgeActorOrgAdmin, ForgeActorDeployKey}

// ForgeBranchRule protects the branches matching Targets. Nil fields are not
// known (live) or not managed (desired); Unknown lists fields the forge hid.
type ForgeBranchRule struct {
	Name                 string              `json:"name"`
	Targets              []string            `json:"targets"`
	RequirePullRequest   *bool               `json:"require_pull_request,omitempty"`
	RequiredApprovals    *int                `json:"required_approvals,omitempty"`
	RequiredStatusChecks *[]string           `json:"required_status_checks,omitempty"`
	BlockForcePush       *bool               `json:"block_force_push,omitempty"`
	BlockDeletion        *bool               `json:"block_deletion,omitempty"`
	LinearHistory        *bool               `json:"linear_history,omitempty"`
	BypassActors         *[]ForgeBypassActor `json:"bypass_actors,omitempty"`

	Unknown []string `json:"unknown,omitempty"`
	// Unmodeled names forge-specific rules in force that the neutral model
	// cannot express, e.g. "github:update". Reported by forges only.
	Unmodeled []string `json:"unmodeled,omitempty"`
}

// ForgeCapabilities says what a forge adapter can do.
type ForgeCapabilities struct {
	ReadSettings     bool `json:"read_settings"`
	WriteSettings    bool `json:"write_settings"`
	ReadBranchRules  bool `json:"read_branch_rules"`
	WriteBranchRules bool `json:"write_branch_rules"`
	// CreateRepo says the forge can create repositories.
	CreateRepo bool `json:"create_repo"`
	// SettingFields and BranchRuleFields are the fields the forge can
	// express. Others are unsupported.
	SettingFields    []string `json:"setting_fields"`
	BranchRuleFields []string `json:"branch_rule_fields"`
}

// Forge is the port to a code forge. Every method returns an error matching
// ErrUnsupported for what Capabilities says it cannot do.
type Forge interface {
	// Kind names the forge, e.g. "github".
	Kind() string
	Capabilities() ForgeCapabilities
	// GetRepo returns ErrForgeRepoNotFound for an unknown repository.
	GetRepo(ctx context.Context, repo ForgeRepoRef) (*ForgeRepoInfo, error)
	// GetRepoByID is GetRepo for the ForgeRepoInfo.ID of a repository, whatever its
	// name is now. host is the web host of the forge.
	GetRepoByID(ctx context.Context, host, id string) (*ForgeRepoInfo, error)
	// GetAccount returns the account that the token for repo belongs to. It
	// returns ErrForgeAccessDenied if there is no token, or none of an account, and a
	// ForgeRefusedError if the forge doesn't take the token.
	GetAccount(ctx context.Context, repo ForgeRepoRef) (*ForgeAccount, error)
	// GetRepoSettings returns ErrForgeRepoNotFound for an unknown repository.
	GetRepoSettings(ctx context.Context, repo ForgeRepoRef) (*ForgeRepoSettings, error)
	// ListBranchRules returns the rules in force, sorted by name. It returns
	// ErrForgeAccessDenied if the token may not list them at all.
	ListBranchRules(ctx context.Context, repo ForgeRepoRef) ([]ForgeBranchRule, error)
	// BranchProtectionChecks returns the names of the checks that a branch requires by
	// settings that ListBranchRules leaves out, such as GitHub's older branch
	// protection, sorted and without duplicates. It is empty if there are none. It
	// returns ErrForgeAccessDenied if the token may not read them, or if nobody can tell.
	BranchProtectionChecks(ctx context.Context, repo ForgeRepoRef, branch string) ([]string, error)
	// ApplySettings sets the non-nil fields of s.
	ApplySettings(ctx context.Context, repo ForgeRepoRef, s ForgeRepoSettings) error
	// ApplyBranchRules makes rules the complete set of branch rules.
	ApplyBranchRules(ctx context.Context, repo ForgeRepoRef, rules []ForgeBranchRule) error
	// CreateRepo creates a repository. It returns ErrForgeRepoExists when
	// the name is taken. There is deliberately no way to delete one.
	CreateRepo(ctx context.Context, req ForgeCreateRepoRequest) (*ForgeCreatedRepo, error)
}

// ForgeVisibility says who can see a repository on its forge.
type ForgeVisibility string

// The visibilities. Internal is everyone in the organization or enterprise.
const (
	ForgePublic   ForgeVisibility = "public"
	ForgeInternal ForgeVisibility = "internal"
	ForgePrivate  ForgeVisibility = "private"
)

// ForgeRepoInfo identifies a repository on its forge.
type ForgeRepoInfo struct {
	// ID never changes. It is the forge's own, and only to be compared.
	ID string
	// Ref has the current name.
	Ref           ForgeRepoRef
	Visibility    ForgeVisibility
	DefaultBranch string
	// CanPush says that the token's account could push to it now. It is never consent.
	CanPush bool
	// ForkOf are the IDs of the repositories that it is a fork of, as far as the forge
	// says, the nearest first.
	ForkOf []string
	// CreatedAt is zero if the forge doesn't say.
	CreatedAt time.Time
}

// ForgeAccount is an account on a forge.
type ForgeAccount struct {
	// ID never changes. It is the forge's own, and only to be compared.
	ID string
	// Login is the current name.
	Login string
}

// ForgeCreateRepoRequest describes a repository to create on a forge.
type ForgeCreateRepoRequest struct {
	Ref         ForgeRepoRef `json:"ref"`
	Description string       `json:"description,omitempty"`
	Private     bool         `json:"private"`
	// AutoInit creates an initial commit. Combine leaves it off so that
	// the first branch it publishes becomes the default branch.
	AutoInit bool `json:"auto_init"`
	// Visibility replaces Private if it is set.
	Visibility ForgeVisibility `json:"visibility,omitempty"`
	// OwnAccount is whether the owner is the account of the token, not an
	// organization.
	OwnAccount bool `json:"own_account,omitempty"`
}

// ForgeCreatedRepo is a repository a forge has just created.
type ForgeCreatedRepo struct {
	// ID is the one of ForgeRepoInfo.
	ID            string       `json:"id,omitempty"`
	Ref           ForgeRepoRef `json:"ref"`
	CloneURL      string       `json:"clone_url"`
	HTMLURL       string       `json:"html_url"`
	DefaultBranch string       `json:"default_branch,omitempty"`
	Private       bool         `json:"private"`
}

// ForgeState is what a forge says about a repository right now.
type ForgeState struct {
	Forge       string            `json:"forge"`
	Repo        ForgeRepoRef      `json:"repo"`
	Settings    ForgeRepoSettings `json:"settings"`
	BranchRules []ForgeBranchRule `json:"branch_rules"`
	// Unknown is ["branch_rules"] when the rules could not be read at all.
	Unknown   []string  `json:"unknown,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
}

// ForgeDesiredSettings are the settings a repository should have on its forge.
// Fields left out are not managed. A nil BranchRules leaves rules unmanaged;
// an empty list means there should be none.
type ForgeDesiredSettings struct {
	Settings    *ForgeRepoSettings `json:"settings,omitempty"`
	BranchRules []ForgeBranchRule  `json:"branch_rules"`
}

// ForgeDesiredRevision is one immutable version of a repository's desired
// forge settings. The newest revision is in force.
type ForgeDesiredRevision struct {
	RepoID       int64
	Revision     int64
	SettingsJSON string
	CreatedBy    string
	Note         string
	CreatedAt    time.Time
}

// ForgeDesiredStore persists desired forge settings revisions.
type ForgeDesiredStore interface {
	// GetLatestForgeDesired returns ErrNotFound when the repo has none.
	GetLatestForgeDesired(ctx context.Context, repoID int64) (*ForgeDesiredRevision, error)
	// ListForgeDesiredRevisions returns the repo's revisions, newest first.
	ListForgeDesiredRevisions(ctx context.Context, repoID int64) ([]*ForgeDesiredRevision, error)
	// CreateForgeDesiredRevision inserts rev, returning
	// ErrForgeDesiredConflict if its number is taken.
	CreateForgeDesiredRevision(ctx context.Context, rev *ForgeDesiredRevision) error
	// ListForgeDesiredRepoIDs returns the IDs of repos with desired settings.
	ListForgeDesiredRepoIDs(ctx context.Context) ([]int64, error)
}
