package domain

import (
	"context"
	"time"
)

// CredentialPurpose is what a person gave a forge token for. It never changes.
type CredentialPurpose string

// Credential purposes.
const (
	CredentialImport CredentialPurpose = "import"
	CredentialGrant  CredentialPurpose = "grant"
)

// CredentialState is the state of a stored forge credential.
type CredentialState string

// Credential states. A reserved credential waits for the one import or
// repository it is for, and has a fixed end time. An ended one has no token.
const (
	CredentialReserved CredentialState = "reserved"
	CredentialActive   CredentialState = "active"
	CredentialEnded    CredentialState = "ended"
)

// CredentialWorkState is the state of one use of a credential.
type CredentialWorkState string

// Work states.
const (
	CredentialWorkQueued    CredentialWorkState = "queued"
	CredentialWorkRunning   CredentialWorkState = "running"
	CredentialWorkDone      CredentialWorkState = "done"
	CredentialWorkCancelled CredentialWorkState = "cancelled"
)

// SealedSecret is an encrypted value and the version of the key it needs.
type SealedSecret struct {
	KeyVersion int64
	Nonce      []byte
	Ciphertext []byte
}

// CredentialOwner is the person that gave a token, as their identity provider
// names them.
type CredentialOwner struct {
	Issuer  string
	Subject string
}

// ForgeCredential is a person's token for a forge, encrypted, with what it may
// be used for.
type ForgeCredential struct {
	ID       string
	Owner    CredentialOwner
	Provider string
	Purpose  CredentialPurpose
	// Secret is empty once the credential ended.
	Secret SealedSecret
	State  CredentialState
	// Actions can be taken away, never added.
	Actions []string
	// Repositories are the exact OWNER/REPO names it is for. They can only
	// become fewer.
	Repositories []string
	// Revision changes with the state, the actions and the repositories.
	Revision int64
	// Operation is what claimed the credential, empty while reserved.
	Operation string
	// Blocked holds a change that is not confirmed yet, as JSON. Until it is,
	// nothing may use the credential.
	Blocked string
	// ExpiresAt is zero if there is no fixed end.
	ExpiresAt   time.Time
	CreatedAt   time.Time
	EndedAt     time.Time
	EndedReason string
}

// CredentialWork is one use of a credential: queued, running or over.
type CredentialWork struct {
	ID         string
	Credential string
	Action     string
	Repository string
	// Revision is the credential's revision that the caller expects.
	Revision int64
	State    CredentialWorkState
	// Session is the server process that runs it.
	Session string
	Reason  string
	Created time.Time
	Updated time.Time
}

// ForgeCredentialState is the single record that ties the credentials in this
// database to the freshness mark outside of it, and to the key.
type ForgeCredentialState struct {
	// Generation is 0 until the first mark was made.
	Generation int64
	// ChangeID is the last tracked change in this database.
	ChangeID string
	// ActiveKey is the version of the key that encrypts, 0 if none was set.
	ActiveKey int64
	// KeyCheck is a known value, encrypted with the active key.
	KeyCheck SealedSecret
}

// CredentialReplica is a running server that has the credential features set up.
type CredentialReplica struct {
	// ID stays the same when a server restarts with the same mark.
	ID          string
	Session     string
	KeyVersions []int64
	Seen        time.Time
}

// ForgeCredentialStore persists encrypted forge credentials. Every method that
// decides or changes something belongs in a transaction that starts with
// LockForgeCredentialState.
type ForgeCredentialStore interface {
	// LockForgeCredentialState reads the state and locks it until the
	// transaction ends. It fails on a read-only or recovering database.
	LockForgeCredentialState(ctx context.Context) (*ForgeCredentialState, error)
	SaveForgeCredentialState(ctx context.Context, state *ForgeCredentialState) error

	CreateForgeCredential(ctx context.Context, c *ForgeCredential) error
	// LockForgeCredential returns ErrNotFound if there is none.
	LockForgeCredential(ctx context.Context, id string) (*ForgeCredential, error)
	UpdateForgeCredential(ctx context.Context, c *ForgeCredential) error
	// ListLiveForgeCredentials lists the credentials that have not ended.
	ListLiveForgeCredentials(ctx context.Context) ([]*ForgeCredential, error)
	// CountForgeCredentialKeys counts the stored tokens per key version.
	CountForgeCredentialKeys(ctx context.Context) (map[int64]int64, error)
	// EndAllForgeCredentials deletes every token and cancels all work.
	EndAllForgeCredentials(ctx context.Context, reason string, at time.Time) error

	CreateCredentialWork(ctx context.Context, w *CredentialWork) error
	// GetCredentialWork returns ErrNotFound if there is none.
	GetCredentialWork(ctx context.Context, id string) (*CredentialWork, error)
	UpdateCredentialWork(ctx context.Context, w *CredentialWork) error
	// ListOpenCredentialWork lists queued and running work, of all credentials
	// if credential is empty.
	ListOpenCredentialWork(ctx context.Context, credential string) ([]*CredentialWork, error)

	SaveCredentialReplica(ctx context.Context, r *CredentialReplica) error
	DeleteCredentialReplica(ctx context.Context, id, session string) error
	ListCredentialReplicas(ctx context.Context) ([]*CredentialReplica, error)
}
