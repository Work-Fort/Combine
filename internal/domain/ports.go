package domain

import (
	"context"
	"io"
	"time"
)

// RepoStore is the port for repository persistence.
type RepoStore interface {
	GetRepoByName(ctx context.Context, name string) (*Repo, error)
	// GetRepoByID returns ErrRepoNotFound when there is none.
	GetRepoByID(ctx context.Context, id int64) (*Repo, error)
	ListRepos(ctx context.Context) ([]*Repo, error)
	ListReposByIdentityID(ctx context.Context, identityID string) ([]*Repo, error)
	CreateRepo(ctx context.Context, repo *Repo) error
	// UpdateRepo writes everything but the project and who may merge.
	UpdateRepo(ctx context.Context, repo *Repo) error
	// SetRepoProject sets the Hive project of a repository, or none if projectID
	// is empty. It returns ErrRepoNotFound if there is no such repository.
	SetRepoProject(ctx context.Context, repoID int64, projectID string) error
	// SetMergeCeiling sets who may merge and increases the revision by one. It
	// returns ErrMergeCeilingStale if the revision is not the expected one, and
	// ErrRepoNotFound when there is no such repository.
	SetMergeCeiling(ctx context.Context, change MergeCeilingChange) error
	DeleteRepoByName(ctx context.Context, name string) error
}

// CollabStore is the port for collaborator persistence.
type CollabStore interface {
	GetCollabByIdentityAndRepo(ctx context.Context, identityID, repo string) (*Collab, error)
	AddCollabByIdentityAndRepo(ctx context.Context, identityID, repo string, level AccessLevel) error
	RemoveCollabByIdentityAndRepo(ctx context.Context, identityID, repo string) error
	ListCollabsByRepo(ctx context.Context, repo string) ([]*Collab, error)
	ListCollabsByRepoAsIdentities(ctx context.Context, repo string) ([]*Identity, error)
}

// SettingStore is the port for settings persistence.
type SettingStore interface {
	GetAnonAccess(ctx context.Context) (AccessLevel, error)
	GetAllowKeylessAccess(ctx context.Context) (bool, error)
	// GetSetting returns ErrNotFound when the key is not set.
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

// LFSStore is the port for Git LFS persistence.
type LFSStore interface {
	CreateLFSObject(ctx context.Context, repoID int64, oid string, size int64) error
	GetLFSObjectByOid(ctx context.Context, repoID int64, oid string) (*LFSObject, error)
	ListLFSObjects(ctx context.Context, repoID int64) ([]*LFSObject, error)
	ListLFSObjectsByName(ctx context.Context, name string) ([]*LFSObject, error)
	DeleteLFSObjectByOid(ctx context.Context, repoID int64, oid string) error
	// LFSUsage returns the size of all LFS objects of each repository, by its ID.
	// Repositories without any are left out.
	LFSUsage(ctx context.Context) (map[int64]int64, error)

	CreateLFSLockForIdentity(ctx context.Context, repoID int64, identityID, path, refname string) error
	ListLFSLocks(ctx context.Context, repoID int64, page, limit int) ([]*LFSLock, error)
	ListLFSLocksWithCount(ctx context.Context, repoID int64, page, limit int) ([]*LFSLock, int64, error)
	ListLFSLocksForIdentity(ctx context.Context, repoID int64, identityID string) ([]*LFSLock, error)
	GetLFSLockForPath(ctx context.Context, repoID int64, path string) (*LFSLock, error)
	GetLFSLockForIdentityPath(ctx context.Context, repoID int64, identityID, path string) (*LFSLock, error)
	GetLFSLockByID(ctx context.Context, id int64) (*LFSLock, error)
	GetLFSLockForIdentityByID(ctx context.Context, repoID int64, identityID string, id int64) (*LFSLock, error)
	DeleteLFSLock(ctx context.Context, repoID, id int64) error
	DeleteLFSLockForIdentityByID(ctx context.Context, repoID int64, identityID string, id int64) error
}

// WebhookStore is the port for webhook persistence.
type WebhookStore interface {
	GetWebhookByID(ctx context.Context, repoID, id int64) (*Webhook, error)
	ListWebhooksByRepoID(ctx context.Context, repoID int64) ([]*Webhook, error)
	// ListWebhooksByRepoIDWhereEvent lists the active webhooks of a repository
	// that subscribe to one of events.
	ListWebhooksByRepoIDWhereEvent(ctx context.Context, repoID int64, events []int) ([]*Webhook, error)
	CreateWebhook(ctx context.Context, repoID int64, url string, contentType int, format string, active bool) (int64, error)
	UpdateWebhookByID(ctx context.Context, repoID, id int64, url string, contentType int, format string, active bool) error
	DeleteWebhookByID(ctx context.Context, id int64) error
	DeleteWebhookForRepoByID(ctx context.Context, repoID, id int64) error

	GetWebhookEventByID(ctx context.Context, id int64) (*WebhookEvent, error)
	ListWebhookEventsByWebhookID(ctx context.Context, webhookID int64) ([]*WebhookEvent, error)
	CreateWebhookEvents(ctx context.Context, webhookID int64, events []int) error
	DeleteWebhookEventsByID(ctx context.Context, ids []int64) error

	// The IDs of deliveries are UUIDs in their canonical form.
	GetWebhookDeliveryByID(ctx context.Context, webhookID int64, id string) (*WebhookDelivery, error)
	GetWebhookDeliveriesByWebhookID(ctx context.Context, webhookID int64) ([]*WebhookDelivery, error)
	ListWebhookDeliveriesByWebhookID(ctx context.Context, webhookID int64) ([]*WebhookDelivery, error)
	// ListFailedWebhookDeliveries lists the failed deliveries of a webhook
	// recorded at or after since, oldest first.
	ListFailedWebhookDeliveries(ctx context.Context, webhookID int64, since time.Time) ([]FailedWebhookDelivery, error)
	CreateWebhookDelivery(ctx context.Context, id string, webhookID int64, event int, url, method string, requestError error, requestHeaders, requestBody string, responseStatus int, responseHeaders, responseBody string, redeliveredFrom *string) error
	DeleteWebhookDeliveryByID(ctx context.Context, webhookID int64, id string) error
}

// IdentityStore persists identity records.
type IdentityStore interface {
	UpsertIdentity(ctx context.Context, id, username, displayName, identityType string) (*Identity, error)
	GetIdentityByID(ctx context.Context, id string) (*Identity, error)
	GetIdentityByUsername(ctx context.Context, username string) (*Identity, error)
	// GetIdentityByPublicKey also sets KeyPrincipal.
	GetIdentityByPublicKey(ctx context.Context, pk AuthorizedKey) (*Identity, error)
	ListIdentities(ctx context.Context) ([]*Identity, error)
	SetIdentityAdmin(ctx context.Context, id string, isAdmin bool) error
	// AddIdentityPublicKey stores owner as the verified principal that added
	// the key; it may be zero.
	AddIdentityPublicKey(ctx context.Context, identityID string, pk AuthorizedKey, owner Principal) error
	RemoveIdentityPublicKey(ctx context.Context, identityID string, keyID int64) error
	ListIdentityPublicKeys(ctx context.Context, identityID string) ([]*PublicKey, error)
}

// APIKeyStore persists scoped cbk_ API keys.
type APIKeyStore interface {
	CreateAPIKey(ctx context.Context, key *APIKey) (*APIKey, error)
	GetAPIKey(ctx context.Context, keyID int64) (*APIKey, *Identity, error)
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, *Identity, error)
	ListAPIKeysByIdentity(ctx context.Context, identityID string) ([]*APIKey, error)
	RevokeAPIKey(ctx context.Context, identityID string, keyID int64) error
	TouchAPIKeyLastUsed(ctx context.Context, keyID int64) error
}

// IssueStore is the port for issue persistence.
type IssueStore interface {
	CreateIssue(ctx context.Context, issue *Issue) error
	GetIssueByNumber(ctx context.Context, repoID, number int64) (*Issue, error)
	ListIssues(ctx context.Context, repoID int64, opts IssueListOptions) ([]*Issue, error)
	UpdateIssue(ctx context.Context, issue *Issue) error

	SetIssueLabels(ctx context.Context, issueID int64, labels []string) error

	CreateIssueComment(ctx context.Context, comment *IssueComment) error
	ListIssueComments(ctx context.Context, issueID int64) ([]*IssueComment, error)
}

// PullRequestStore is the port for pull request persistence.
type PullRequestStore interface {
	CreatePullRequest(ctx context.Context, pr *PullRequest) error
	GetPullRequestByNumber(ctx context.Context, repoID, number int64) (*PullRequest, error)
	ListPullRequests(ctx context.Context, repoID int64, opts PullRequestListOptions) ([]*PullRequest, error)
	UpdatePullRequest(ctx context.Context, pr *PullRequest) error
	// ListAllPullRequests lists pull requests of several repositories,
	// most recently updated first.
	ListAllPullRequests(ctx context.Context, opts AllPullRequestsOptions) ([]*PullRequest, error)
	// CountAllPullRequests counts the pull requests ListAllPullRequests
	// matches, ignoring Limit and Offset.
	CountAllPullRequests(ctx context.Context, opts AllPullRequestsOptions) (int, error)
}

// ReviewStore is the port for pull request review persistence.
type ReviewStore interface {
	CreateReview(ctx context.Context, review *PullRequestReview) error
	ListReviewsByPRID(ctx context.Context, prID int64) ([]*PullRequestReview, error)

	// ListReviewVerdicts returns the reviews of several pull requests by pull
	// request ID, oldest first, without their bodies and comments.
	ListReviewVerdicts(ctx context.Context, prIDs []int64) (map[int64][]*PullRequestReview, error)

	CreateReviewComment(ctx context.Context, comment *ReviewComment) error
	ListReviewComments(ctx context.Context, reviewID int64) ([]*ReviewComment, error)

	// GetSavedReviewState returns an empty state when the identity has saved
	// none for the pull request.
	GetSavedReviewState(ctx context.Context, prID int64, identityID string) (*SavedReviewState, error)
	// PutSavedReviewState replaces the whole state.
	PutSavedReviewState(ctx context.Context, state *SavedReviewState) error
	// ClearReviewDrafts removes the drafts from a saved state, if there is one.
	ClearReviewDrafts(ctx context.Context, prID int64, identityID string) error
}

// PolicyStore persists immutable authorization policy revisions.
type PolicyStore interface {
	// GetLatestPolicyRevision returns ErrNotFound when none exist.
	GetLatestPolicyRevision(ctx context.Context) (*PolicyRevision, error)
	// GetLatestPolicyRevisionNumber returns 0 when none exist.
	GetLatestPolicyRevisionNumber(ctx context.Context) (int64, error)
	GetPolicyRevision(ctx context.Context, revision int64) (*PolicyRevision, error)
	// ListPolicyRevisions returns revisions newest first, without PolicyJSON.
	ListPolicyRevisions(ctx context.Context) ([]*PolicyRevision, error)
	// CreatePolicyRevision inserts rev.Revision, returning ErrPolicyConflict
	// if that number is already taken.
	CreatePolicyRevision(ctx context.Context, rev *PolicyRevision) error
}

// UpstreamEventStore persists per-repository upstream event feeds.
type UpstreamEventStore interface {
	// EnsureUpstreamFeed returns the repo's feed, creating it if needed.
	EnsureUpstreamFeed(ctx context.Context, repoID int64) (*UpstreamFeed, error)
	// DeleteUpstreamFeed drops the feed with its events and poll state.
	DeleteUpstreamFeed(ctx context.Context, repoID int64) error
	ListUpstreamPollStates(ctx context.Context, repoID int64) ([]*UpstreamPollState, error)
	// GetUpstreamItem returns ErrNotFound when the item is unknown.
	GetUpstreamItem(ctx context.Context, repoID int64, kind, key string) (*UpstreamItem, error)
	ListActiveUpstreamItems(ctx context.Context, repoID int64, kind string) ([]*UpstreamItem, error)
	// CommitUpstreamPoll atomically stores events, items and poll state, and
	// advances c.Feed.Version. Events whose ID is already in the feed are
	// skipped. The Seq of each event is set to its number in the feed, or to 0
	// if it was skipped. It returns ErrUpstreamFeedChanged if c.Feed is out of date.
	CommitUpstreamPoll(ctx context.Context, c *UpstreamPollCommit) error
	// ListUpstreamEvents returns a consistent page of events after a sequence number.
	ListUpstreamEvents(ctx context.Context, repoID, after int64, limit int) (*UpstreamEventPage, error)
	// PruneUpstreamEvents deletes events and inactive items recorded before
	// the cutoff. The newest event of each feed is always kept.
	PruneUpstreamEvents(ctx context.Context, before time.Time) (int64, error)
}

// ForcePublishStore persists the audit trail of force-publishes.
type ForcePublishStore interface {
	CreateForcePublish(ctx context.Context, p *ForcePublish) error
	FinishForcePublish(ctx context.Context, id, result string, at time.Time) error
	// ListForcePublishes returns the records of a repository name, newest first.
	ListForcePublishes(ctx context.Context, repo string) ([]*ForcePublish, error)
}

// SuperAdminAuditStore persists the audit trail of super admin changes.
type SuperAdminAuditStore interface {
	CreateSuperAdminAudit(ctx context.Context, a *SuperAdminAudit) error
	// ListSuperAdminAudit returns up to limit records, newest first.
	ListSuperAdminAudit(ctx context.Context, limit int) ([]*SuperAdminAudit, error)
}

// DelegationAuditStore persists the audit trail of calls on behalf of others.
type DelegationAuditStore interface {
	CreateDelegationAudit(ctx context.Context, a *DelegationAudit) error
	// ListDelegationAudit returns up to limit records, newest first.
	ListDelegationAudit(ctx context.Context, limit int) ([]*DelegationAudit, error)
}

// Store is the composite port for all persistence operations.
type Store interface {
	RepoStore
	CollabStore
	SettingStore
	SettingChangeStore
	NetworkSettingsStore
	LFSStore
	WebhookStore
	IdentityStore
	APIKeyStore
	IssueStore
	PullRequestStore
	ReviewStore
	PolicyStore
	UpstreamEventStore
	ForcePublishStore
	SuperAdminAuditStore
	DelegationAuditStore
	SetupGrantStore
	ProvisioningStore
	ImportStore
	ForgeGrantStore
	ContributionStore
	WorkflowActionStore
	BuildReceiptStore
	RevisionTransferStore
	ImportSourceStore
	TeamDirectoryStore
	PolicyBundleStore
	ForgeDesiredStore
	ForgeCIRerunStore
	ForgeCIStateStore
	WebBundleStore
	ForgeCredentialStore
	GitStateStore

	// NOTE: Combine-specific deviation from Nexus/Hive convention.
	// Neither service exposes Transaction on their Store interface.
	// Combine needs this because Backend performs cross-store atomic
	// operations (e.g., DeleteRepository deletes repo + LFS objects).
	Transaction(ctx context.Context, fn func(tx Store) error) error

	Ping(ctx context.Context) error
	io.Closer
}
