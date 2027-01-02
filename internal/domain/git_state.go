package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	// ErrGitRepoDeleted is returned for a change to a repository that was deleted.
	ErrGitRepoDeleted = errors.New("git repository was deleted")
	// ErrGitGenerationStale is returned for a change that was prepared for an
	// earlier generation of a repository.
	ErrGitGenerationStale = errors.New("git repository has a newer generation")
	// ErrGitPushStateChanged is returned when a push isn't in the expected state.
	ErrGitPushStateChanged = errors.New("git push is in another state")
	// ErrObjectDeletionQueued is returned when an object to publish is about to
	// be deleted.
	ErrObjectDeletionQueued = errors.New("object is queued for deletion")
	// ErrInvalidGitState is returned for a change that makes no sense, whatever
	// the repository has.
	ErrInvalidGitState = errors.New("invalid git state change")

	// ErrGitObjectNotFound is returned when a repository lacks a Git object.
	ErrGitObjectNotFound = errors.New("git object not found")
	// ErrGitPackInvalid is returned for a pack or index that is damaged, or that
	// Git would not write.
	ErrGitPackInvalid = errors.New("invalid git pack")
	// ErrGitPackIncomplete is returned for a pack whose objects need others that
	// neither the pack nor the repository has.
	ErrGitPackIncomplete = errors.New("git pack misses objects")
	// ErrGitLimit is returned when Git data exceeds a configured limit.
	ErrGitLimit = errors.New("git data exceeds a configured limit")
	// ErrGitBusy is returned when other requests use the memory that one needs.
	// It may work later.
	ErrGitBusy = errors.New("not enough memory free for git data")
)

// GitStateStore persists what object storage can't change atomically: the refs of
// repositories, and which packs belong to them. It has no Git objects, and no row
// for each of them.
//
// Every change names the generation it was prepared for, and is refused if the
// repository was deleted or has another one. To read a repository, list its refs
// before its packs: then the packs have everything that the refs need.
type GitStateStore interface {
	// CreateGitRepoState starts an empty repository with generation 1. It returns
	// ErrAlreadyExists if the ID was ever used.
	CreateGitRepoState(ctx context.Context, repoID int64, headTarget string) error
	// GetGitRepoState also returns deleted repositories, and ErrNotFound if there
	// never was one.
	GetGitRepoState(ctx context.Context, repoID int64) (*GitRepoState, error)
	// SetGitHead sets the ref that HEAD points to. It need not exist.
	SetGitHead(ctx context.Context, repoID, generation int64, target string) error
	// SetGitLastModified sets LastModified, to the millisecond.
	SetGitLastModified(ctx context.Context, repoID, generation int64, at time.Time) error
	// SetGitLFSURL sets LFSURL.
	SetGitLFSURL(ctx context.Context, repoID, generation int64, url string) error
	// DeleteGitRepoState refuses all later changes, removes the refs and packs,
	// and queues the files of the packs for deletion. It can be repeated.
	DeleteGitRepoState(ctx context.Context, repoID int64) error

	// GetGitRef returns ErrReferenceNotExist when there is none.
	GetGitRef(ctx context.Context, repoID int64, name string) (*GitRef, error)
	// ListGitRefs returns the refs in the order of the bytes of their names.
	ListGitRefs(ctx context.Context, repoID int64) ([]GitRef, error)
	// CompareAndSwapRefs makes all updates or none. If a ref isn't where its
	// update expects it, it returns a *GitRefConflictError.
	CompareAndSwapRefs(ctx context.Context, change GitRefChange) error

	// PublishGitPack adds a pack to its repository and sets its state, its manifest
	// version and its time. It returns ErrAlreadyExists if the generation has the pack.
	PublishGitPack(ctx context.Context, pack *GitPack) error
	// ListGitPacks returns the live packs of a generation, newest first.
	ListGitPacks(ctx context.Context, repoID, generation int64) ([]GitPack, error)

	// CreateGitPendingPush sets both times of the push.
	CreateGitPendingPush(ctx context.Context, push *GitPendingPush) error
	GetGitPendingPush(ctx context.Context, id string) (*GitPendingPush, error)
	// UpdateGitPendingPush writes the state, reservation and keys of a push. It
	// returns ErrGitPushStateChanged if the push isn't in the state from.
	UpdateGitPendingPush(ctx context.Context, push *GitPendingPush, from GitPushState) error
	// ListGitPendingPushes returns pushes last changed before a time, oldest first.
	ListGitPendingPushes(ctx context.Context, before time.Time, limit int) ([]GitPendingPush, error)
	DeleteGitPendingPush(ctx context.Context, id string) error

	// QueueObjectDeletions skips keys that are queued already.
	QueueObjectDeletions(ctx context.Context, repoID int64, keys []string) error
	// ListObjectDeletions returns those with the fewest attempts first.
	ListObjectDeletions(ctx context.Context, limit int) ([]ObjectDeletion, error)
	// FailObjectDeletion counts an attempt that failed.
	FailObjectDeletion(ctx context.Context, id int64, reason string) error
	// FinishObjectDeletion removes an entry whose object is gone.
	FinishObjectDeletion(ctx context.Context, id int64) error
}

// GitRepoState is the state of a repository in object storage.
type GitRepoState struct {
	RepoID int64
	// Generation is part of the key of every pack.
	Generation int64
	// ManifestVersion counts the changes to the set of packs.
	ManifestVersion int64
	// HeadTarget is the full name of the ref that HEAD points to.
	HeadTarget string
	// LastModified is the time that GitRepositories.SetLastModified saved, or zero.
	LastModified time.Time
	// LFSURL is the LFS endpoint that a mirror gets its objects from, or empty.
	LFSURL string
	// DeletedAt is zero unless the repository was deleted.
	DeletedAt time.Time
	UpdatedAt time.Time
}

// GitRef is a ref and the object it points to.
type GitRef struct {
	Name, OID string
	UpdatedAt time.Time
}

// GitRefUpdate moves a ref from one object to another. ZeroOID as the old one
// creates the ref, and as the new one deletes it.
type GitRefUpdate struct {
	Name, Old, New string
}

// GitRefChange is a set of updates that are made together.
type GitRefChange struct {
	RepoID, Generation int64
	Updates            []GitRefUpdate
}

// Validate checks what doesn't depend on the repository.
func (c GitRefChange) Validate() error {
	seen := make(map[string]bool, len(c.Updates))
	for _, u := range c.Updates {
		switch {
		case !ValidGitRefName(u.Name):
			return fmt.Errorf("%w: ref name %q", ErrInvalidGitState, u.Name)
		case !ValidGitOID(u.Old) || !ValidGitOID(u.New):
			return fmt.Errorf("%w: object ID for %s", ErrInvalidGitState, u.Name)
		case u.Old == ZeroOID && u.New == ZeroOID:
			return fmt.Errorf("%w: %s is neither created nor deleted", ErrInvalidGitState, u.Name)
		case seen[u.Name]:
			return fmt.Errorf("%w: %s is changed twice", ErrInvalidGitState, u.Name)
		}
		seen[u.Name] = true
	}
	return nil
}

// GitRefConflictError says which ref stopped a change. It is an ErrRefConflict.
type GitRefConflictError struct {
	Name, Expected, Actual string
	// Other is the ref whose name doesn't go together with Name, if that is the
	// reason: Git can't have both a and a/b.
	Other string
}

func (e *GitRefConflictError) Error() string {
	if e.Other != "" {
		return fmt.Sprintf("ref %s can't exist next to %s", e.Name, e.Other)
	}
	return fmt.Sprintf("ref %s is at %s, not %s", e.Name, e.Actual, e.Expected)
}

// Unwrap returns ErrRefConflict.
func (e *GitRefConflictError) Unwrap() error { return ErrRefConflict }

// GitPackState says whether a pack is in use.
type GitPackState string

const (
	// GitPackLive is a pack that readers use.
	GitPackLive GitPackState = "live"
	// GitPackRetired is a pack that others replaced, kept for earlier readers.
	GitPackRetired GitPackState = "retired"
)

// GitPack is a pack in object storage with its index. Its files never change.
type GitPack struct {
	RepoID, Generation int64
	ID                 string
	PackKey, IdxKey    string
	// Size is that of the pack, without the index.
	Size, ObjectCount int64
	State             GitPackState
	// ManifestVersion is the first version that has the pack.
	ManifestVersion int64
	CreatedAt       time.Time
}

// Validate checks a pack to be published.
func (p *GitPack) Validate() error {
	if p.ID == "" || p.PackKey == "" || p.IdxKey == "" || p.PackKey == p.IdxKey || p.Size <= 0 || p.ObjectCount <= 0 {
		return fmt.Errorf("%w: incomplete pack", ErrInvalidGitState)
	}
	if IsPendingKey(p.PackKey) || IsPendingKey(p.IdxKey) {
		return fmt.Errorf("%w: pack %s is still pending", ErrInvalidGitState, p.ID)
	}
	return nil
}

// GitPushState says how far a push is.
type GitPushState string

const (
	// GitPushStaging is a push whose objects are being received and checked.
	GitPushStaging GitPushState = "staging"
	// GitPushPublishing is a push whose objects are complete, and whose refs may
	// or may not be changed.
	GitPushPublishing GitPushState = "publishing"
	// GitPushCommitted is set together with the refs.
	GitPushCommitted GitPushState = "committed"
	// GitPushAborted is a push that changed nothing and has to be cleaned up.
	GitPushAborted GitPushState = "aborted"
)

// GitPendingPush records a push before it stores anything, so that what it left
// behind is known after a crash, and its result after a lost answer.
type GitPendingPush struct {
	ID                   string
	RepoID, Generation   int64
	ReservationID        string
	StagingKeys          []string
	State                GitPushState
	CreatedAt, UpdatedAt time.Time
}

// ObjectDeletion is an object that still has to be deleted from object storage.
type ObjectDeletion struct {
	ID         int64
	StorageKey string
	RepoID     int64
	Attempts   int
	LastError  string
	CreatedAt  time.Time
}

// ValidGitOID reports whether s is a full SHA-1 object ID in lowercase, or ZeroOID.
func ValidGitOID(s string) bool {
	return len(s) == len(ZeroOID) && strings.Trim(s, "0123456789abcdef") == ""
}

// ValidGitRefName reports whether s is the full name of a ref that Git accepts.
func ValidGitRefName(s string) bool {
	rest, ok := strings.CutPrefix(s, "refs/")
	if !ok || rest == "" || strings.Contains(s, "..") || strings.Contains(s, "@{") ||
		strings.HasSuffix(s, ".") || strings.ContainsAny(s, " ~^:?*[\\\x7f") {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 {
			return false
		}
	}
	for part := range strings.SplitSeq(s, "/") {
		if part == "" || part[0] == '.' || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
