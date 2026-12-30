package domain

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"
)

// Exact-revision transfer: one Fort offers the commits base..head of a repository to one
// identity of another Fort, which imports exactly those into quarantine. The rules are in
// workfort/combine/v1/revision_transfer.proto.

// TransferReason says why a transfer was refused, as in RevisionTransferErrorCode.
type TransferReason string

// The reasons that the application and its adapters give.
const (
	TransferInvalidRequest         TransferReason = "invalid_request"
	TransferOfferNotFound          TransferReason = "offer_not_found"
	TransferOfferRevoked           TransferReason = "offer_revoked"
	TransferOfferExpired           TransferReason = "offer_expired"
	TransferPeerUnconfigured       TransferReason = "peer_unconfigured"
	TransferSourceUnavailable      TransferReason = "source_unavailable"
	TransferSourceMismatch         TransferReason = "source_mismatch"
	TransferRecipientMismatch      TransferReason = "recipient_mismatch"
	TransferBaseNotApproved        TransferReason = "base_not_approved"
	TransferNonLinearHistory       TransferReason = "non_linear_history"
	TransferEmptyRange             TransferReason = "empty_range"
	TransferExtraRefs              TransferReason = "extra_refs"
	TransferUnexpectedPrerequisite TransferReason = "unexpected_prerequisite"
	TransferUnexpectedObjects      TransferReason = "unexpected_objects"
	TransferUnsafeContent          TransferReason = "unsafe_content"
	TransferLimitExceeded          TransferReason = "limit_exceeded"
	TransferDigestMismatch         TransferReason = "digest_mismatch"
	TransferConflict               TransferReason = "conflict"
	TransferTrunkForbidden         TransferReason = "trunk_forbidden"
	TransferAlreadyPromoted        TransferReason = "already_promoted"
	TransferImportNotFound         TransferReason = "import_not_found"
)

// The limits that TransferLimitExceeded names in its field.
const (
	TransferLimitBundle       = "bundle_size_bytes"
	TransferLimitDecompressed = "decompressed_bytes"
	TransferLimitObjects      = "object_count"
	TransferLimitCommits      = "commit_shas"
	TransferLimitTime         = "verification_time"
)

// TransferError is a refused transfer. Any other error is a fault in Combine.
type TransferError struct {
	Reason TransferReason
	// Field is the part of the request, offer or limits that the reason is about.
	Field string
	// ImportID is the import that is in the way of another one.
	ImportID string
	// Cause is for the log only.
	Cause error
}

func (e *TransferError) Error() string {
	s := string(e.Reason)
	if e.Field != "" {
		s += " (" + e.Field + ")"
	}
	if e.Cause != nil {
		s += ": " + e.Cause.Error()
	}
	return s
}

func (e *TransferError) Unwrap() error { return e.Cause }

// RefuseTransfer returns a TransferError. field may be empty.
func RefuseTransfer(reason TransferReason, field string) error {
	return &TransferError{Reason: reason, Field: field}
}

// TransferLimits bound one bundle.
type TransferLimits struct {
	BundleBytes, DecompressedBytes int64
	Objects, Commits               int
	// Verification is how long making and checking a bundle may take.
	Verification time.Duration
}

// DefaultTransferLimits are those of the contract.
func DefaultTransferLimits() TransferLimits {
	return TransferLimits{BundleBytes: 32 << 20, DecompressedBytes: 256 << 20, Objects: 50000, Commits: 64, Verification: time.Minute}
}

// TransferCommit is one commit in a bundle.
type TransferCommit struct {
	SHA, Tree string
	Parents   []string
	// Unsafe is set if its files include .gitmodules, a submodule or a Git LFS pointer.
	Unsafe bool
}

// TransferBundle is what a Git bundle contains.
type TransferBundle struct {
	SHA256 string
	Size   int64
	// Refs are the objects of its refs, and Prerequisites the commits it needs.
	Refs, Prerequisites []string
	// DecompressedBytes and ObjectCount are about the objects sent, without those that
	// complete a thin pack.
	DecompressedBytes int64
	ObjectCount       int
	// Commits are those of base..head, parents first.
	Commits []TransferCommit
	// UnexpectedObjects is set if the objects sent aren't exactly those that head
	// reaches and base doesn't.
	UnexpectedObjects bool
}

// CommitSHAs returns the IDs of the commits, parents first.
func (b *TransferBundle) CommitSHAs() []string {
	out := make([]string, len(b.Commits))
	for i, c := range b.Commits {
		out[i] = c.SHA
	}
	return out
}

// CheckEnvelope refuses a bundle whose size, refs or prerequisites are wrong.
func (b *TransferBundle) CheckEnvelope(base, head string, lim TransferLimits) error {
	switch {
	case b.Size > lim.BundleBytes:
		return RefuseTransfer(TransferLimitExceeded, TransferLimitBundle)
	case !slices.Equal(b.Refs, []string{head}):
		return RefuseTransfer(TransferExtraRefs, "")
	case !slices.Equal(b.Prerequisites, []string{base}):
		return RefuseTransfer(TransferUnexpectedPrerequisite, "")
	}
	return nil
}

// CheckChain refuses commits that aren't one chain of single parents from base to head.
func (b *TransferBundle) CheckChain(base, head string, lim TransferLimits) error {
	switch {
	case len(b.Commits) == 0:
		return RefuseTransfer(TransferEmptyRange, "")
	case len(b.Commits) > lim.Commits:
		return RefuseTransfer(TransferLimitExceeded, TransferLimitCommits)
	}
	parent := base
	for _, c := range b.Commits {
		if !slices.Equal(c.Parents, []string{parent}) {
			return RefuseTransfer(TransferNonLinearHistory, "")
		}
		parent = c.SHA
	}
	if parent != head {
		return RefuseTransfer(TransferNonLinearHistory, "")
	}
	return nil
}

// Check applies every rule for bundles of the contract. Both Forts use it.
func (b *TransferBundle) Check(base, head string, lim TransferLimits) error {
	if err := b.CheckEnvelope(base, head, lim); err != nil {
		return err
	}
	switch {
	case b.DecompressedBytes > lim.DecompressedBytes:
		return RefuseTransfer(TransferLimitExceeded, TransferLimitDecompressed)
	case b.ObjectCount > lim.Objects:
		return RefuseTransfer(TransferLimitExceeded, TransferLimitObjects)
	}
	if err := b.CheckChain(base, head, lim); err != nil {
		return err
	}
	if b.UnexpectedObjects {
		return RefuseTransfer(TransferUnexpectedObjects, "")
	}
	if slices.ContainsFunc(b.Commits, func(c TransferCommit) bool { return c.Unsafe }) {
		return RefuseTransfer(TransferUnsafeContent, "")
	}
	return nil
}

// TransferRevision is what an offer and the receipt of its import have in common.
type TransferRevision struct {
	OfferID                    string
	SourceFortID, SourceRepoID string
	TargetFortID, TargetRepoID string
	// PeerPrincipal is the identity of the target Fort's Combine at the source.
	PeerPrincipal              string
	BaseSHA, HeadSHA, HeadTree string
	// Commits are parents first.
	Commits           []string
	BundleSHA256      string
	BundleSize        int64
	DecompressedBytes int64
	ObjectCount       int
}

// OfferStatus is the state of an offer. The zero value is unknown.
type OfferStatus int

// The states of an offer.
const (
	OfferUnknown OfferStatus = iota
	OfferActive
	OfferRevoked
	OfferExpired
)

// RevisionOffer is an offer that this Fort made, or that a peer confirmed. The times are
// in whole milliseconds.
type RevisionOffer struct {
	TransferRevision
	// RepoID is the repository here. It is 0 for the offer of a peer.
	RepoID               int64
	IdempotencyKey       string
	CreatedAt, ExpiresAt time.Time
	// RevokedAt is zero unless it was revoked.
	RevokedAt time.Time
	// Status is what a peer says. For an own offer, use StatusAt.
	Status OfferStatus
}

// StatusAt returns the state of an own offer.
func (o *RevisionOffer) StatusAt(now time.Time) OfferStatus {
	switch {
	case !o.RevokedAt.IsZero():
		return OfferRevoked
	case !o.ExpiresAt.After(now):
		return OfferExpired
	}
	return OfferActive
}

// RevisionImport is the receipt of a verified import.
type RevisionImport struct {
	ID string
	// RepoID is the repository here, the same as TargetRepoID.
	RepoID int64
	TransferRevision
	ImportedAt time.Time
	Promoted   bool
	// Promotion is also set, without Promoted, while a promotion runs, so that one that
	// was cut off can be completed.
	Promotion Promotion
}

// Promotion is where an import became visible.
type Promotion struct {
	Branch, By string
	At         time.Time
}

// QuarantineRef is the ref of an import in its quarantine repository.
func QuarantineRef(importID string) string { return "refs/workfort/imports/" + importID }

// TransferCallKind tells the calls that have an idempotency key apart.
type TransferCallKind string

// The kinds of calls.
const (
	TransferCallOffer  TransferCallKind = "offer"
	TransferCallImport TransferCallKind = "import"
)

// TransferCall is a call that succeeded, kept to give the same answer again.
type TransferCall struct {
	Kind TransferCallKind
	// CallerID, RepoID and Key identify it within its kind.
	CallerID string
	RepoID   int64
	Key      string
	// Request is a digest of the request, and ResultID the offer or import.
	Request, ResultID string
}

// RevisionTransferStore persists offers, receipts and calls.
type RevisionTransferStore interface {
	AddRevisionOffer(ctx context.Context, o *RevisionOffer) error
	// GetRevisionOffer returns ErrNotFound if there is none.
	GetRevisionOffer(ctx context.Context, id string) (*RevisionOffer, error)
	// RevokeRevisionOffer does nothing if the offer is revoked already.
	RevokeRevisionOffer(ctx context.Context, id string, at time.Time) error

	// AddRevisionImport returns false and changes nothing if there is an import of the
	// same revision, or of the same offer.
	AddRevisionImport(ctx context.Context, i *RevisionImport) (bool, error)
	// These three return ErrNotFound if there is none.
	GetRevisionImport(ctx context.Context, repoID int64, id string) (*RevisionImport, error)
	FindRevisionImportByOffer(ctx context.Context, repoID int64, sourceFortID, offerID string) (*RevisionImport, error)
	// FindRevisionImport looks for the target and source repository, principal, base
	// and head of r.
	FindRevisionImport(ctx context.Context, repoID int64, r TransferRevision) (*RevisionImport, error)
	// ListRevisionImports returns up to limit imports, the last one first and then by
	// ID, after a position if it is set.
	ListRevisionImports(ctx context.Context, repoID int64, after *RevisionImportPosition, limit int) ([]*RevisionImport, error)
	// SetRevisionImportPromotion saves p for an import that isn't promoted yet, and
	// makes it promoted if done. It returns false if it was promoted already.
	SetRevisionImportPromotion(ctx context.Context, repoID int64, id string, p Promotion, done bool) (bool, error)

	// AddTransferCall returns false and changes nothing if the key is taken.
	AddTransferCall(ctx context.Context, c TransferCall) (bool, error)
	// GetTransferCall returns ErrNotFound if there is none.
	GetTransferCall(ctx context.Context, kind TransferCallKind, callerID string, repoID int64, key string) (*TransferCall, error)
}

// RevisionImportPosition is the place of an import in a list.
type RevisionImportPosition struct {
	ImportedAt time.Time
	ID         string
}

// ReceivedBundle is an uploaded bundle in isolated storage. Nothing in it was checked.
type ReceivedBundle struct {
	// Name is how RevisionFiles finds it.
	Name   string
	SHA256 string
	Size   int64
}

// RevisionFiles makes, checks and keeps the Git side of transfers. Nothing of it can be
// reached by a Git client or a browse route, until PromoteImport.
type RevisionFiles interface {
	// MakeOffer makes a bundle of base..head of a repository, checks it, and keeps it for
	// an offer. It returns a TransferError if that breaks a rule or limit, or if base or
	// head isn't a commit there.
	MakeOffer(ctx context.Context, repo, offerID, base, head string, lim TransferLimits) (*TransferBundle, error)
	// OpenOffer returns ErrNotFound if there is no bundle.
	OpenOffer(offerID string) (io.ReadCloser, error)
	// RemoveOffer deletes the bundle, if there is one.
	RemoveOffer(offerID string) error
	// OfferIDs returns the offers with a bundle.
	OfferIDs() ([]string, error)

	// Receive stores an upload of at most limit bytes, or returns a TransferError. The
	// caller must Discard it.
	Receive(ctx context.Context, r io.Reader, limit int64) (*ReceivedBundle, error)
	Discard(b *ReceivedBundle) error
	// Inspect unpacks a bundle in isolation and says what is in it. It stops early, with
	// a TransferError, at the first rule or limit that is broken.
	Inspect(ctx context.Context, repo string, b *ReceivedBundle, base, head string, lim TransferLimits) (*TransferBundle, error)
	// Quarantine keeps the objects of an inspected bundle for an import.
	Quarantine(ctx context.Context, b *ReceivedBundle, repoID int64, importID, head string) error
	// QuarantinedIDs returns the imports of a repository that have objects.
	QuarantinedIDs(repoID int64) ([]string, error)
	// RemoveQuarantined deletes the objects of an import.
	RemoveQuarantined(repoID int64, importID string) error
	// PromoteImport copies the objects of an import into a repository and creates a
	// branch at head, without running hooks. It returns ErrRefConflict if the branch
	// exists at another commit.
	PromoteImport(ctx context.Context, repoID int64, importID, repo, branch, head string) error

	// Clean deletes what calls left that were cut off. Only for the start.
	Clean() error
}

// ErrTransferPeer is returned for a source that isn't in the configuration.
var ErrTransferPeer = errors.New("this Fort is not a configured source")

// RevisionSources asks the Forts that Combine is configured to import from.
type RevisionSources interface {
	// Principal returns Combine's own identity at a source, or ErrTransferPeer.
	Principal(fortID string) (string, error)
	// Offer returns the metadata of an offer as the source has it now. It returns
	// ErrTransferPeer, or ErrNotFound if the source has no such offer for Combine. Any
	// other error means that the source gave no usable answer.
	Offer(ctx context.Context, fortID, offerID string) (*RevisionOffer, error)
}
