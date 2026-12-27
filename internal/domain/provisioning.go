package domain

import (
	"context"
	"errors"
	"time"
)

// ErrFirstPush is returned for a push that its author may only make as the first
// one of a new repository, and that isn't that.
var ErrFirstPush = errors.New("this is not the first push of a new repository")

// What a policy has to give a service by name for each call on behalf of others.
const (
	CapDelegateWebhookCreate            = "delegate:webhook-create"
	CapDelegateRepoConditionalDelete    = "delegate:repo-conditional-delete"
	CapDelegateWebhookConditionalDelete = "delegate:webhook-conditional-delete"
)

// PushRepoIDEnv tells the hooks of a push the ID of the repository that the push
// was allowed for. Its name may belong to another one by then.
const PushRepoIDEnv = "COMBINE_REPO_ID"

// ProvisioningKey is the replay key of a call on behalf of someone else. Combine
// derives all but Key itself.
type ProvisioningKey struct {
	CallerID     string
	ActorIssuer  string
	ActorSubject string
	TeamID       string
	Operation    string
	Key          string
}

// ProvisioningOperation is what is stored with a ProvisioningKey.
type ProvisioningOperation struct {
	ID string
	ProvisioningKey
	// RequestHash is of the normalized request.
	RequestHash string
	// Done is set together with the effects in the database. The fields after
	// ProjectID are only complete then.
	Done      bool
	RepoName  string
	ProjectID string
	// ResourceID is the repository or webhook that was created or removed.
	ResourceID string
	// Revision is the one that the resource had when it was created.
	Revision int64
	Status   int
	// Result is the original answer, in ProtoJSON. It has no secrets.
	Result    string
	CreatedAt time.Time
	DoneAt    time.Time
}

// RepoOrigin says for whom a service created a repository.
type RepoOrigin struct {
	Issuer  string
	Subject string
	// Run identifies the provisioning run, with its caller, actor and team.
	Run string
}

// RepoUse is whether and how a repository was used and changed.
type RepoUse struct {
	RepoID    int64
	Name      string
	ProjectID string
	Ceiling   MergeCeiling
	// Revision counts the changes to the settings.
	Revision int64
	// Used never becomes false again.
	Used bool
	// Origin is zero unless a service created the repository for a person.
	Origin RepoOrigin
	// FirstPushRef and FirstPushSHA are the push that the creator started the
	// repository with. FirstPushDone is set once it can't be repeated.
	FirstPushRef  string
	FirstPushSHA  string
	FirstPushDone bool
}

// WebhookUse is the part of a webhook that a conditional cleanup looks at.
type WebhookUse struct {
	ID, RepoID, Revision int64
}

// ProvisioningStore persists the operations of calls on behalf of others, and
// what conditional cleanup needs to know. The Lock methods keep the row locked
// until the end of the transaction. Outside of one they only read.
type ProvisioningStore interface {
	// ReserveProvisioning stores op, which is not done. It returns false and
	// changes nothing if the key is taken.
	ReserveProvisioning(ctx context.Context, op *ProvisioningOperation) (bool, error)
	// LockProvisioning returns ErrNotFound if the key is unknown.
	LockProvisioning(ctx context.Context, key ProvisioningKey) (*ProvisioningOperation, error)
	// GetProvisioning returns ErrNotFound if there is no operation with this ID.
	GetProvisioning(ctx context.Context, id string) (*ProvisioningOperation, error)
	// FindProvisioning returns the finished operation of this kind that created the
	// resource, or ErrNotFound.
	FindProvisioning(ctx context.Context, operation, resourceID string) (*ProvisioningOperation, error)
	// FinishProvisioning stores the result of a reserved operation.
	FinishProvisioning(ctx context.Context, op *ProvisioningOperation) error
	// ReleaseProvisioning forgets an operation that isn't done.
	ReleaseProvisioning(ctx context.Context, id string) error

	// LockRepoUse returns ErrRepoNotFound if there is no such repository.
	LockRepoUse(ctx context.Context, repoID int64) (*RepoUse, error)
	// SetRepoOrigin is for the transaction that creates the repository. It makes it
	// unused, with revision 1.
	SetRepoOrigin(ctx context.Context, repoID int64, origin RepoOrigin) error
	// MarkRepoUsed does nothing if there is no such repository. The store does it
	// by itself for issues, pull requests and webhooks. LFS files, LFS locks and
	// collaborators change the revision instead.
	MarkRepoUsed(ctx context.Context, repoID int64) error
	ClaimFirstPush(ctx context.Context, repoID int64, ref, sha string) error
	// FinishFirstPush does nothing if there was no such push.
	FinishFirstPush(ctx context.Context, repoID int64) error

	// CreateRunWebhook creates a webhook that doesn't count as a use, because the
	// run that created the repository asks for it. It returns ErrAlreadyExists if
	// the repository has this URL.
	CreateRunWebhook(ctx context.Context, w *Webhook) (int64, error)
	// LockWebhookUse returns ErrNotFound if there is no such webhook.
	LockWebhookUse(ctx context.Context, id int64) (*WebhookUse, error)
	// DeleteRunWebhook deletes a webhook without counting it as a use.
	DeleteRunWebhook(ctx context.Context, id int64) error
}

// StagedRepo is the directory of a repository that has no name yet.
type StagedRepo string

// RepoFiles is the port for the directories of repositories that are created and
// removed on behalf of others. A directory is never adopted: each one says which
// operation made it, and only complete ones get a name.
type RepoFiles interface {
	// Stage makes an empty repository for an operation, where nobody can reach it.
	Stage(ctx context.Context, operationID, description, refFormat string) (StagedRepo, error)
	// Publish gives a staged repository its name in one step. It returns
	// ErrRepoExist if there is anything with that name.
	Publish(staged StagedRepo, name string) error
	// Discard removes a staged repository, if it is still there.
	Discard(staged StagedRepo) error
	// MadeBy returns the operation that made the directory with this name, if it
	// says so, and whether there is anything with that name.
	MadeBy(name string) (operationID string, exists bool, err error)
	// Withdraw removes a repository that the operation made and that has no record,
	// so that its name is free. It takes the name away in one step first.
	Withdraw(operationID, name string) error
	// Retire takes the repository away from its name in one step, and keeps it for
	// Restore. It does nothing if there is no such directory.
	Retire(operationID, name string) error
	// Restore undoes Retire, if the operation did that.
	Restore(operationID, name string) error
	// Clean removes what the operation staged and retired.
	Clean(operationID string) error
	// Operations lists the operations that Clean has something to do for.
	Operations() ([]string, error)
	// HasRefs reports whether the repository has a branch, tag or other ref.
	HasRefs(ctx context.Context, name string) (bool, error)
	// SetDefaultBranch sets the default branch, which need not exist yet.
	SetDefaultBranch(ctx context.Context, name, branch string) error
}

// StartRights is the port for the policy that the first push into a repository
// needs.
type StartRights interface {
	// MayStartRepo reports whether caller, who isn't an agent, may push and may
	// create a repository with this name for the project.
	MayStartRepo(ctx context.Context, caller Caller, name, projectID string) bool
}

// InvalidWebhookError says why a webhook can't have its settings.
type InvalidWebhookError struct{ Reason string }

func (e *InvalidWebhookError) Error() string { return e.Reason }

// WebhookRules is the port for the check of the settings of a new webhook.
type WebhookRules interface {
	// CheckWebhook sets the content type of h, and returns the numbers of the
	// events without duplicates. It returns an *InvalidWebhookError for settings
	// that can't be used, and for a URL that Combine doesn't send to.
	CheckWebhook(ctx context.Context, h *Webhook, contentType string, events []string) ([]int, error)
}
