package domain

import (
	"context"
	"errors"
	"time"
)

// ImageTarget is an image repository in a container registry (Factory). The IDs are
// immutable, and the last two are only unique within one registry.
type ImageTarget struct {
	FactoryID, NamespaceID, ImageRepoID string
}

// BuildDispatch is Combine's own record of a build that it started. It never changes, and
// outlives the repository.
type BuildDispatch struct {
	RepoID int64
	// NexusAuthority is the proven identity of the Nexus that the build was given to. It
	// is not an address. Job IDs are only unique within one.
	NexusAuthority string
	BuildJobID     string
	OutputKey      string
	// Attempts are the attempts of the job that may give a receipt.
	Attempts []int32
	// CommitSHA is the full ID of the commit to build.
	CommitSHA string
	// WorkflowRef is for display. WorkflowRevision is the immutable revision of it.
	WorkflowRef, WorkflowRevision string
	// BuilderIdentity is whom Combine authorized to build.
	BuilderIdentity string
	// Target is where the image has to be published.
	Target    ImageTarget
	CreatedAt time.Time
}

// BuildReceipt says that a build published an image, as verified at VerifiedAt. It never
// changes.
type BuildReceipt struct {
	ID               string
	RepoID           int64
	CommitSHA        string
	BuildJobID       string
	Attempt          int32
	OutputKey        string
	WorkflowRef      string
	WorkflowRevision string
	BuilderIdentity  string
	Target           ImageTarget
	Digest           string
	MediaType        string
	// VerifiedAt is in whole milliseconds.
	VerifiedAt time.Time
}

// BuildReceiptCall is a successful call to verify a build, kept to give the same answer
// again.
type BuildReceiptCall struct {
	// CallerID, RepoID and Key identify it.
	CallerID string
	RepoID   int64
	Key      string
	// The request.
	BuildJobID string
	Attempt    int32
	OutputKey  string
	// The answer.
	Created   bool
	ReceiptID string
}

// SameRequest reports whether both calls ask for the same.
func (c BuildReceiptCall) SameRequest(o BuildReceiptCall) bool {
	return c.BuildJobID == o.BuildJobID && c.Attempt == o.Attempt && c.OutputKey == o.OutputKey
}

// BuildReceiptQuery selects receipts of one repository, the last verified first and then
// by ID.
type BuildReceiptQuery struct {
	RepoID int64
	// CommitSHA is empty for all commits.
	CommitSHA string
	// Targets are the image repositories that count. None means no receipts.
	Targets []ImageTarget
	// After continues behind a receipt, if set.
	After *BuildReceiptPosition
	Limit int
}

// BuildReceiptPosition is the place of a receipt in a list.
type BuildReceiptPosition struct {
	VerifiedAt time.Time
	ID         string
}

// BuildReceiptStore persists build records and receipts. Neither can be changed or
// deleted.
type BuildReceiptStore interface {
	// AddBuildDispatch returns false and changes nothing if there is a record for the
	// repository, job ID and output already, also if another Nexus has that job.
	AddBuildDispatch(ctx context.Context, d *BuildDispatch) (bool, error)
	// GetBuildDispatch returns ErrNotFound if there is none.
	GetBuildDispatch(ctx context.Context, repoID int64, jobID, outputKey string) (*BuildDispatch, error)
	// ListImageTargets returns where the builds of a repository publish, in a fixed order.
	ListImageTargets(ctx context.Context, repoID int64) ([]ImageTarget, error)

	// AddBuildReceipt returns false and changes nothing if the output has a receipt.
	AddBuildReceipt(ctx context.Context, r *BuildReceipt) (bool, error)
	// GetBuildReceipt and FindBuildReceipt return ErrNotFound if there is none.
	GetBuildReceipt(ctx context.Context, repoID int64, id string) (*BuildReceipt, error)
	FindBuildReceipt(ctx context.Context, repoID int64, jobID string, attempt int32, outputKey string) (*BuildReceipt, error)
	ListBuildReceipts(ctx context.Context, q BuildReceiptQuery) ([]*BuildReceipt, error)

	// AddBuildReceiptCall returns false and changes nothing if the key is taken.
	AddBuildReceiptCall(ctx context.Context, c BuildReceiptCall) (bool, error)
	// GetBuildReceiptCall returns ErrNotFound if there is none.
	GetBuildReceiptCall(ctx context.Context, callerID string, repoID int64, key string) (*BuildReceiptCall, error)
}

var (
	// ErrNexusNotConfigured is returned for a Nexus that isn't in the configuration.
	ErrNexusNotConfigured = errors.New("this Nexus is not configured")
	// ErrNexusIdentity is returned if the server at the address of a Nexus proves another
	// identity.
	ErrNexusIdentity = errors.New("another identity answered for this Nexus")
)

// BuildJob is what Nexus says about the current attempt of a job. Everything a submitter
// may write as they like, such as the owner, is left out.
type BuildJob struct {
	ID      string
	Attempt int32
	State   string
	// ResolvedSourceCommit is the commit that Nexus fetched. Empty means unknown.
	ResolvedSourceCommit string
	// Sink is nil if nothing was published.
	Sink *BuildSink
}

// BuildSink is what Nexus published from a job.
type BuildSink struct {
	Type string
	// Digest is SHA-256 in hex, without a prefix.
	Digest string
	// Image is nil for anything but an image.
	Image *BuildSinkImage
}

// BuildSinkImage is an image that Nexus published.
type BuildSinkImage struct {
	Target                               ImageTarget
	OutputKey, MediaType, ManifestDigest string
}

// BuildJobs asks the Nexus instances that Combine trusts.
type BuildJobs interface {
	// BuildJob asks the Nexus with this identity, and no other. It returns
	// ErrNexusNotConfigured, ErrNexusIdentity, or ErrNotFound if it has no such job. Any
	// other error means that it couldn't be asked.
	BuildJob(ctx context.Context, authority, jobID string) (*BuildJob, error)
}

// RegistryCredential is what a caller signed in to Combine with, to be shown to a
// registry. It is empty if the caller has nothing that a registry knows.
type RegistryCredential struct{ bearer string }

// NewRegistryCredential returns the credential with an OIDC token. Never use an API key
// of Combine.
func NewRegistryCredential(oidcToken string) RegistryCredential {
	return RegistryCredential{oidcToken}
}

// Bearer returns the token, or an empty string.
func (c RegistryCredential) Bearer() string { return c.bearer }

// String and GoString keep the token out of logs.
func (c RegistryCredential) String() string   { return "[registry credential]" }
func (c RegistryCredential) GoString() string { return c.String() }

// ImageRegistries are the Factory instances in Combine's configuration. Each question is
// asked as the caller, so that the registry decides what they may see. Combine has no
// access of its own.
type ImageRegistries interface {
	// Readable returns those of targets that the caller may read now, in their order. The
	// ones of registries that aren't configured are never among them. It fails if any
	// configured registry can't be asked, whether or not a target is there, so that a
	// failure doesn't tell what exists.
	Readable(ctx context.Context, as RegistryCredential, targets []ImageTarget) ([]ImageTarget, error)
	// Image returns ErrNotFound if the image isn't there. What it returns is what the
	// registry said: compare its IDs.
	Image(ctx context.Context, as RegistryCredential, t ImageTarget, digest string) (*ContainerImage, error)
	// Repository returns ErrNotFound if it was deleted or the caller may not read it.
	Repository(ctx context.Context, as RegistryCredential, t ImageTarget) (*ImageRepository, error)
	// Images returns a page of images. It returns ErrNotFound like Repository, and
	// ErrPageToken for a wrong token.
	Images(ctx context.Context, as RegistryCredential, t ImageTarget, pageSize int, pageToken string) (*ContainerImagePage, error)
}

// ErrPageToken is returned for a page token that doesn't belong to the list.
var ErrPageToken = errors.New("invalid page token")

// ImageRepository is an image repository as its registry describes it. The names are for
// display and for pulling.
type ImageRepository struct {
	Target         ImageTarget
	Name, FullName string
	CreatedAt      time.Time
}

// ContainerImagePage is one page of the images in a repository.
type ContainerImagePage struct {
	Images         []*ContainerImage
	RegistryOrigin string
	NextPageToken  string
}

// ContainerImage is a manifest or index in a registry.
type ContainerImage struct {
	Target                      ImageTarget
	FullName, Digest, MediaType string
	SizeBytes                   int64
	PushedAt                    time.Time
	PushedBy, PullRef           string
	Tags                        []ImageTag
	Platforms                   []ImagePlatform
	Claims                      *ImageClaims
}

// ImageTag is a tag that points to an image.
type ImageTag struct {
	Name, PullRef string
	// Protected tags can't be moved or deleted.
	Protected bool
	UpdatedAt time.Time
	PushedBy  string
}

// ImagePlatform is one platform of an image.
type ImagePlatform struct {
	Digest, OS, Architecture, Variant, MediaType string
	SizeBytes                                    int64
}

// ImageClaims is what the client that pushed an image wrote about it. Nobody checked it,
// so it never counts for a BuildReceipt.
type ImageClaims struct {
	Annotations, Labels                 map[string]string
	ImportSourceRef, ImportSourceDigest *string
}
