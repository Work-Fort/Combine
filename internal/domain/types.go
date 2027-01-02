package domain

import (
	"encoding"
	"errors"
	"time"
)

// AccessLevel is the level of access allowed to a repo.
type AccessLevel int

const (
	// NoAccess does not allow access to the repo.
	NoAccess AccessLevel = iota

	// ReadOnlyAccess allows read-only access to the repo.
	ReadOnlyAccess

	// ReadWriteAccess allows read and write access to the repo.
	ReadWriteAccess

	// AdminAccess allows read, write, and admin access to the repo.
	AdminAccess
)

// String returns the string representation of the access level.
func (a AccessLevel) String() string {
	switch a {
	case NoAccess:
		return "no-access"
	case ReadOnlyAccess:
		return "read-only"
	case ReadWriteAccess:
		return "read-write"
	case AdminAccess:
		return "admin-access"
	default:
		return "unknown"
	}
}

// ParseAccessLevel parses an access level string.
func ParseAccessLevel(s string) AccessLevel {
	switch s {
	case "no-access":
		return NoAccess
	case "read-only":
		return ReadOnlyAccess
	case "read-write":
		return ReadWriteAccess
	case "admin-access":
		return AdminAccess
	default:
		return AccessLevel(-1)
	}
}

var (
	_ encoding.TextMarshaler   = AccessLevel(0)
	_ encoding.TextUnmarshaler = (*AccessLevel)(nil)
)

// MarshalText implements encoding.TextMarshaler.
func (a AccessLevel) MarshalText() ([]byte, error) {
	return []byte(a.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (a *AccessLevel) UnmarshalText(text []byte) error {
	l := ParseAccessLevel(string(text))
	if l < 0 {
		return ErrInvalidAccessLevel
	}
	*a = l
	return nil
}

// ErrInvalidAccessLevel is returned when an invalid access level is provided.
var ErrInvalidAccessLevel = errors.New("invalid access level")

// Upstream sync modes controlling inbound scheduled pull behavior for an upstream remote.
const (
	UpstreamSyncOff    = "off"
	UpstreamSyncManual = "manual"
	UpstreamSyncAuto   = "auto"
)

// Repo is a Git repository.
type Repo struct {
	ID   int64
	Name string
	// ProjectName is only a label.
	ProjectName string
	// ProjectID is the Hive project that the repository belongs to, or empty. The
	// team that owns the project may have access through it.
	ProjectID              string
	Description            string
	Private                bool
	Mirror                 bool
	Hidden                 bool
	IdentityID             *string
	UpstreamURL            string
	UpstreamPublicBranches []string
	UpstreamPublicTags     []string
	UpstreamSyncMode       string
	UpstreamAllowTrunkPush bool
	// UpstreamAllowTrunkForcePush additionally lets repo admins force-publish trunk.
	UpstreamAllowTrunkForcePush bool
	UpstreamLastSyncAt          *time.Time
	UpstreamLastSyncStatus      string
	UpstreamLastSyncError       string
	// UpstreamEvents opts the repo into polling its GitHub upstream for events.
	UpstreamEvents bool
	// UpstreamReleaseWorkflow names the Actions workflow that builds releases.
	UpstreamReleaseWorkflow string
	// UpstreamByGrant is whether Combine may reach the upstream only with a grant of
	// a person (ForgeGrant), never with its own access. Only CreateRepo sets it.
	UpstreamByGrant bool
	// Merge method policy, mirroring GitHub's per-repository settings.
	// Squash is disabled by default so conventional-commit history (and the
	// semver tooling built on it) is preserved.
	AllowSquashMerge bool
	AllowMergeCommit bool
	AllowRebaseMerge bool
	// Who may merge, see MergeCeiling. Only SetMergeCeiling of the store changes
	// these three: CreateRepo and UpdateRepo ignore them, so that saving an older
	// copy of the repository can't undo a change.
	MergeCeiling          MergeCeiling
	MergeCeilingRevision  int64
	MergeCeilingUpdatedAt *time.Time
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// ApplyDefaultMergePolicy sets the default merge method policy (merge commits
// and rebase allowed, squash disabled) when no method is enabled at all. An
// all-disabled policy is never valid, so this is safe to call on any repo.
func (r *Repo) ApplyDefaultMergePolicy() {
	if !r.AllowSquashMerge && !r.AllowMergeCommit && !r.AllowRebaseMerge {
		r.AllowMergeCommit = true
		r.AllowRebaseMerge = true
	}
}

// AllowsMergeMethod reports whether the repository policy permits method.
func (r *Repo) AllowsMergeMethod(method MergeMethod) bool {
	switch method {
	case MergeMethodMerge:
		return r.AllowMergeCommit
	case MergeMethodSquash:
		return r.AllowSquashMerge
	case MergeMethodRebase:
		return r.AllowRebaseMerge
	default:
		return false
	}
}

// RepoOptions are options for creating or updating a repository.
type RepoOptions struct {
	Private                bool
	Description            string
	ProjectName            string
	ProjectID              string
	Mirror                 bool
	Hidden                 bool
	LFS                    bool
	LFSEndpoint            string
	UpstreamURL            string
	UpstreamPublicBranches []string
	UpstreamPublicTags     []string
	UpstreamSyncMode       string
	UpstreamAllowTrunkPush bool
}

// PublicKey represents an SSH public key belonging to an identity.
type PublicKey struct {
	ID        int64
	PublicKey string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Collab represents a repository collaborator.
type Collab struct {
	ID          int64
	RepoID      int64
	IdentityID  string
	AccessLevel AccessLevel
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Settings represents a settings record.
type Settings struct {
	ID        int64
	Key       string
	Value     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// LFSObject is a Git LFS object.
type LFSObject struct {
	ID        int64
	Oid       string
	Size      int64
	RepoID    int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

// LFSLock is a Git LFS lock.
type LFSLock struct {
	ID         int64
	Path       string
	IdentityID string
	RepoID     int64
	Refname    string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Identity represents an authenticated identity stored locally.
type Identity struct {
	ID          string // External subject / canonical ID, primary key
	Username    string // Canonical username (preferred_username or sub)
	DisplayName string // Human-readable display name
	Type        string // "user", "agent", "service"
	IsAdmin     bool   // Local admin flag
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// KeyPrincipal is the verified principal that added the public key this
	// identity was looked up by. It is zero after any other lookup.
	KeyPrincipal Principal
}

const (
	IdentityTypeUser    = "user"
	IdentityTypeAgent   = "agent"
	IdentityTypeService = "service"
)

// APIKey represents a scoped cbk_ API key (stored SHA-256 hashed at rest).
type APIKey struct {
	ID         int64      `json:"id"`
	IdentityID string     `json:"identity_id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyHash    string     `json:"-"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	// Principal is the verified caller that created the key, if known. Only
	// GetAPIKey and GetAPIKeyByHash load it.
	Principal Principal `json:"-"`
}

// IssueStatus represents the status of an issue.
type IssueStatus string

const (
	IssueStatusOpen       IssueStatus = "open"
	IssueStatusInProgress IssueStatus = "in_progress"
	IssueStatusClosed     IssueStatus = "closed"
)

// IssueResolution represents the resolution of a closed issue.
type IssueResolution string

const (
	IssueResolutionNone      IssueResolution = ""
	IssueResolutionFixed     IssueResolution = "fixed"
	IssueResolutionWontfix   IssueResolution = "wontfix"
	IssueResolutionDuplicate IssueResolution = "duplicate"
)

// Issue is a repository issue.
type Issue struct {
	ID         int64  // Global autoincrement PK (internal)
	Number     int64  // Per-repo issue number (user-facing)
	RepoID     int64  // FK to repos.id
	AuthorID   string // FK to identities.id
	Title      string
	Body       string
	Status     IssueStatus
	Resolution IssueResolution
	AssigneeID *string  // FK to identities.id, nullable
	Labels     []string // Denormalized from issue_labels table
	CreatedAt  time.Time
	UpdatedAt  time.Time
	ClosedAt   *time.Time
}

// IssueComment is a comment on an issue.
type IssueComment struct {
	ID        int64
	IssueID   int64  // FK to issues.id (global PK)
	AuthorID  string // FK to identities.id
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PullRequestStatus represents the status of a pull request.
type PullRequestStatus string

const (
	PullRequestStatusOpen   PullRequestStatus = "open"
	PullRequestStatusMerged PullRequestStatus = "merged"
	PullRequestStatusClosed PullRequestStatus = "closed"
)

// MergeMethod represents a pull request merge strategy.
type MergeMethod string

const (
	MergeMethodMerge  MergeMethod = "merge"
	MergeMethodSquash MergeMethod = "squash"
	MergeMethodRebase MergeMethod = "rebase"
)

// PullRequest is a repository pull request.
type PullRequest struct {
	ID           int64  // Global autoincrement PK (internal)
	Number       int64  // Per-repo number (shared with issues)
	RepoID       int64  // FK to repos.id
	AuthorID     string // FK to identities.id
	Title        string
	Body         string
	SourceBranch string
	TargetBranch string
	Status       PullRequestStatus
	MergeMethod  *MergeMethod // Set when merged
	MergedBy     *string      // FK to identities.id, nullable
	AssigneeID   *string      // FK to identities.id, nullable
	CreatedAt    time.Time
	UpdatedAt    time.Time
	MergedAt     *time.Time
	ClosedAt     *time.Time
	// BaseSHA and HeadSHA are the target and source branch commits when the
	// pull request was merged or closed, so its diff outlives the branches.
	// Both are empty while it is open.
	BaseSHA string
	HeadSHA string
}

// PullRequestListOptions controls filtering for ListPullRequests.
type PullRequestListOptions struct {
	Status   *PullRequestStatus
	AuthorID *string
}

// AllPullRequestsOptions controls ListAllPullRequests.
type AllPullRequestsOptions struct {
	// RepoIDs are the repositories to list; none lists nothing.
	RepoIDs []int64
	// Status, if set, filters by status.
	Status *PullRequestStatus
	// Query, if set, keeps pull requests whose title, source or target
	// branch or author username contains it (case-insensitive).
	Query string
	// NumberPrefix, if set, keeps pull requests whose number starts with these
	// digits, and lists the lowest numbers first.
	NumberPrefix string
	Limit        int
	Offset       int
}

// ReviewState represents the state of a pull request review.
type ReviewState string

const (
	ReviewStatePending          ReviewState = "pending"
	ReviewStateApproved         ReviewState = "approved"
	ReviewStateChangesRequested ReviewState = "changes_requested"
	ReviewStateCommented        ReviewState = "commented"
)

// PullRequestReview is a review on a pull request.
type PullRequestReview struct {
	ID       int64  // Global PK
	PRID     int64  // FK to pull_requests.id
	AuthorID string // FK to identities.id
	State    ReviewState
	Body     string
	// HeadSHA is the commit that was reviewed. It is empty if that isn't known.
	HeadSHA   string
	Comments  []*ReviewComment // Populated on read
	CreatedAt time.Time
}

// ReviewComment is a line-level comment on a file in a PR review.
type ReviewComment struct {
	ID        int64
	ReviewID  int64  // FK to pull_request_reviews.id
	Path      string // File path in diff
	Line      int    // Line number
	Side      string // "left" or "right"
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// SavedReviewState is what one identity has not finished of its review of a
// pull request.
type SavedReviewState struct {
	PRID       int64  // FK to pull_requests.id
	IdentityID string // FK to identities.id
	// HeadSHA is the head at which ViewedFiles were viewed.
	HeadSHA     string
	ViewedFiles []string
	Drafts      []ReviewDraft
}

// ReviewDraft is a line-level comment that its author has not sent yet.
type ReviewDraft struct {
	ID   string `json:"id"` // Chosen by the client
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"` // "left" or "right"
	Body string `json:"body"`
}

// IssueListOptions controls filtering for ListIssues.
type IssueListOptions struct {
	Status     *IssueStatus
	Label      *string
	AssigneeID *string
}

// Webhook body formats.
const (
	// WebhookFormatLegacy is Combine's own JSON or form payload.
	WebhookFormatLegacy = "legacy"
	// WebhookFormatStandard is the Standard Webhooks body with a
	// workfort.combine.v1 message as data.
	WebhookFormatStandard = "standard"
)

// Webhook is a repository webhook.
type Webhook struct {
	ID          int64
	RepoID      int64
	URL         string
	ContentType int
	Format      string // WebhookFormatLegacy or WebhookFormatStandard
	Active      bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// WebhookEvent is a webhook event.
type WebhookEvent struct {
	ID        int64
	WebhookID int64
	Event     int
	CreatedAt time.Time
}

// WebhookDelivery is a webhook delivery.
type WebhookDelivery struct {
	// ID is a UUID in its canonical form.
	ID              string
	WebhookID       int64
	Event           int
	RequestURL      string
	RequestMethod   string
	RequestError    string
	RequestHeaders  string
	RequestBody     string
	ResponseStatus  int
	ResponseHeaders string
	ResponseBody    string
	CreatedAt       time.Time
	// RedeliveredFrom is the delivery that this one sent again, if any.
	RedeliveredFrom *string
}

// FailedWebhookDelivery is a delivery that got no 2xx answer.
type FailedWebhookDelivery struct {
	ID string
	// Redelivered reports whether it was sent again, whatever came of that.
	Redelivered bool
}
