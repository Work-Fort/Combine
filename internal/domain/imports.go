package domain

import (
	"context"
	"errors"
	"time"
)

// What a policy has to give a service by name for each call about an import on
// behalf of others. None of them implies another.
const (
	CapDelegateImportStart  = "delegate:import-start"
	CapDelegateImportStatus = "delegate:import-status"
	CapDelegateImportCancel = "delegate:import-cancel"
	CapDelegateImportResume = "delegate:import-resume"
)

// The same for each call about a work item. Neither merging nor taking a publication
// back comes with any other one.
const (
	CapDelegateWorkflowPublish  = "delegate:workflow-publish-branch"
	CapDelegateWorkflowOpenPR   = "delegate:workflow-pr-open"
	CapDelegateWorkflowUpdatePR = "delegate:workflow-pr-update"
	CapDelegateWorkflowMerge    = "delegate:workflow-merge"
	CapDelegateWorkflowStatus   = "delegate:workflow-status"
	CapDelegateWorkflowRevoke   = "delegate:workflow-revoke-publication"
)

// ImportState is the state of an import in the background. All but running and
// waiting are final.
type ImportState string

// The states of an import.
const (
	ImportRunning   ImportState = "running"
	ImportWaiting   ImportState = "waiting" // for a new confirmation of the audience
	ImportPublished ImportState = "published"
	ImportFailed    ImportState = "failed"
	ImportCancelled ImportState = "cancelled"
	ImportExpired   ImportState = "expired"
)

// The phases of a running import.
const (
	ImportFetching   = "fetching"
	ImportChecking   = "checking"
	ImportPublishing = "publishing"
)

// ImportWait is how long staged content waits for a confirmation, counted from the
// end of the fetch.
const ImportWait = 24 * time.Hour

// Keys in the settings table for the limits of imports, and their defaults.
const (
	SettingImportMaxSize       = "import_max_size"
	SettingImportMaxDuration   = "import_max_duration"
	SettingImportMaxConcurrent = "import_max_concurrent"

	DefaultImportMaxSize       = "5GiB"
	DefaultImportMaxDuration   = time.Hour
	DefaultImportMaxConcurrent = 4

	MinImportDuration      = time.Minute
	MaxImportDuration      = 24 * time.Hour
	MaxImportMaxConcurrent = 64
)

// ImportLimits are the limits for imports.
type ImportLimits struct {
	// Bytes is for the staged content on the disk.
	Bytes int64
	// Duration is for the fetch, from the start of the import.
	Duration time.Duration
	// Running is how many run at once.
	Running int
}

// RepoImport is an import into a new repository on behalf of a person.
type RepoImport struct {
	// ID is that of the ProvisioningOperation that started it.
	ID string
	// ProvisioningKey is that of the start.
	ProvisioningKey
	PlanID, RunID, StepID string
	// Caller is the service that started it, without its credential. Its rights are
	// checked again before the content becomes visible.
	Caller ImportCaller

	// ImportRef is the ImportSource that it reads, or empty for a public one.
	ImportRef string
	// Provider names the forge of the source, or is empty if it isn't a known one.
	Provider string
	// SourceURL is where the source was read, after redirects.
	SourceURL string
	// DefaultBranch is the one of the source. It may be empty.
	DefaultBranch string

	Name        string
	Description string
	ProjectID   string
	Ceiling     MergeCeiling
	// Audience is the number of the scope in the contract, and AudienceDigest what
	// the person confirmed for it.
	Audience       int32
	AudienceDigest string
	// Run identifies the provisioning run, as in RepoOrigin.
	Run string
	// GrantID is the ForgeGrant that the import has reserved, or empty.
	GrantID string
	// UpstreamBaseRef is set for contributing through a fork: the branch upstream that
	// pull requests go into. The rest is in the grant.
	UpstreamBaseRef string

	State         ImportState
	Phase         string
	ReceivedBytes int64
	// ErrorCode is the number of the error code in the contract, or 0.
	ErrorCode    int32
	ErrorMessage string
	// RepoID is set once it is published, with the first revision.
	RepoID   int64
	Revision int64

	// Worker has the import until LeaseUntil. Nobody else touches its files then.
	Worker     string
	LeaseUntil time.Time

	CreatedAt, UpdatedAt time.Time
	// FetchedAt is set once all content is staged. The source is not asked again.
	FetchedAt time.Time
	// StagedUntil is when a waiting import expires.
	StagedUntil time.Time
	// DisposedAt is when it was certain that no staged content is left.
	DisposedAt time.Time
}

// ImportCaller is what is kept of the Caller that started an import.
type ImportCaller struct {
	Username   string    `json:"username,omitempty"`
	Scopes     []string  `json:"scopes"`
	AuthMethod string    `json:"auth_method,omitempty"`
	Type       string    `json:"type,omitempty"`
	Principal  Principal `json:"principal"`
}

// Final reports whether the import has ended.
func (i *RepoImport) Final() bool { return i.State != ImportRunning && i.State != ImportWaiting }

// Leased reports whether a worker has the import at this time.
func (i *RepoImport) Leased(now time.Time) bool { return i.Worker != "" && now.Before(i.LeaseUntil) }

// ImportStore persists imports.
type ImportStore interface {
	// CreateImport returns false and changes nothing if the step has another import
	// that is published, or whose staged content may still be there.
	CreateImport(ctx context.Context, i *RepoImport) (bool, error)
	// LockImport returns ErrNotFound if there is no such import. It keeps the row
	// locked until the end of the transaction. Outside of one it only reads.
	LockImport(ctx context.Context, id string) (*RepoImport, error)
	// FindStepImport returns the import that keeps the step of i from having
	// another one, or ErrNotFound.
	FindStepImport(ctx context.Context, i *RepoImport) (*RepoImport, error)
	// SaveImport writes everything that can change after the start.
	SaveImport(ctx context.Context, i *RepoImport) error
	// ListOpenImports returns the IDs of the imports that still need something done:
	// all but the published ones and those whose staged content is gone.
	ListOpenImports(ctx context.Context) ([]string, error)
	CountRunningImports(ctx context.Context) (int, error)
}

// ImportFiles is the port for the staged content of imports. Nobody can reach it by
// a name.
type ImportFiles interface {
	RepoFiles
	// Seal marks a staged repository as the complete content of the operation. It
	// happens in one step, so that a server that is cut off never leaves half of it.
	Seal(operationID string, staged StagedRepo) error
	// Sealed returns the complete content of the operation, if there is any.
	Sealed(operationID string) (StagedRepo, bool, error)
	// Unpublish makes the repository with this name the sealed content again. The
	// caller makes sure that the operation made it and that it has no record.
	Unpublish(operationID, name string) error
	// SetStagedBranch sets the default branch, if the repository has that branch.
	SetStagedBranch(ctx context.Context, staged StagedRepo, branch string) error
}

// Errors of a PublicSource.
var (
	// ErrSourceNotPublic means that the source can't be read without credentials.
	ErrSourceNotPublic = errors.New("the source can't be read without credentials")
	// ErrSourceUnsupported means that Combine can't store what the source has.
	ErrSourceUnsupported = errors.New("the source has an unsupported format")
	// ErrSourceTooLarge means that the content is over the limit.
	ErrSourceTooLarge = errors.New("the source is over the size limit")
)

// ImportSource is a repository that a person can read with their own token, for
// one import. The token itself is a ForgeCredential.
type ImportSource struct {
	// Ref is what others get to know. It is useless without the person.
	Ref string
	// Owner, TeamID, the account and the repository are what it is bound to.
	Owner  CredentialOwner
	TeamID string
	// Provider names the forge.
	Provider string
	// URL is the address that Git reads.
	URL string
	// Repo and Account are what the forge said when the source was made.
	Repo    ForgeRepoInfo
	Account ForgeAccount
	// Credential is the ID of the token, and CredentialRevision its revision once
	// the import had started.
	Credential         string
	CredentialRevision int64
	// OperationID is the import that used it, or empty.
	OperationID string
	CreatedAt   time.Time
	// ExpiresAt is until when an import may start.
	ExpiresAt time.Time
}

// Name is OWNER/REPO.
func (s *ImportSource) Name() string { return s.Repo.Ref.Owner + "/" + s.Repo.Ref.Name }

// ImportSourceStore persists import sources, which never include a token.
type ImportSourceStore interface {
	CreateImportSource(ctx context.Context, s *ImportSource) error
	// GetImportSource returns ErrNotFound if there is none.
	GetImportSource(ctx context.Context, ref string) (*ImportSource, error)
	// UseImportSource gives the source to an import. It returns ErrNotFound if
	// there is none that is unused.
	UseImportSource(ctx context.Context, ref, operationID string, credentialRevision int64) error
}

// SourceAccess is how a PublicSource may reach servers.
type SourceAccess struct {
	// Check refuses an address that must not be read, and returns how to reach it.
	// It is asked for every address, redirects included.
	Check func(ctx context.Context, rawURL string) (UpstreamNetwork, error)
	// Resolver looks up the hosts, and AllowPrivate allows private addresses.
	Resolver     HostResolver
	AllowPrivate bool
}

// SourceRepo is a repository that anybody can read.
type SourceRepo struct {
	// URL is where it is after redirects.
	URL string
	// DefaultBranch is empty if the source doesn't say.
	DefaultBranch string
}

// PublicSource is the port for reading Git repositories of other servers without any
// credential. It has none, and must not be given one.
type PublicSource interface {
	// Probe checks that the repository can be read, and follows redirects.
	Probe(ctx context.Context, access SourceAccess, rawURL string) (*SourceRepo, error)
	// Fetch gets all branches and tags into staged, and nothing else: no LFS
	// objects, submodules or other addresses that the content names. It follows no
	// redirects and runs nothing. It stops with ErrSourceTooLarge above maxBytes.
	// progress gets the bytes on the disk from time to time.
	Fetch(ctx context.Context, access SourceAccess, rawURL string, staged StagedRepo, maxBytes int64, progress func(int64)) error
}

// SignedInSource is the port for reading a repository that needs a credential. It
// gets none: run is what adds it.
type SignedInSource interface {
	// FetchWith is PublicSource.Fetch, but run runs the one Git command. run gives
	// it a credential for exactly rawURL, and must not let it follow redirects.
	FetchWith(ctx context.Context, access SourceAccess, rawURL string, staged StagedRepo, maxBytes int64, progress func(int64),
		run func(ctx context.Context, call ForgeGitCall) error) error
}
