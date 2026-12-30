// Package transfers exchanges exact revisions with other Forts
// (workfort/combine/v1/revision_transfer.proto). As the source, Combine offers the commits
// base..head to one identity of another Fort. As the target, it imports exactly those into a
// quarantine that nobody can read, and shows them on a review branch only when somebody
// promotes them. The caller must have been authorized before.
package transfers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/log/v2"
	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	defaultLifetime = 24 * time.Hour
	maxLifetime     = 7 * 24 * time.Hour
	maxKey          = 128
	maxID           = 255
	maxBranch       = 200
	headsPrefix     = "refs/heads/"
)

var (
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fullSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// badBranch finds what Git doesn't allow in the name of a branch, and full ref names.
	badBranch = regexp.MustCompile(`^$|^HEAD$|^@$|^-|^/|/$|^\.|/\.|//|\.\.|@\{|[\x00-\x20\x7f~^:?*\[\\]|\.lock(/|$)|\.$|^refs/`)
)

// Branches says what a repository's settings allow.
type Branches interface {
	// ApprovedTransferBase reports whether imported commits may build on a branch.
	ApprovedTransferBase(ctx context.Context, repo *domain.Repo, branch string) (bool, error)
	// ProtectedBranch reports whether a branch is the default or a protected one.
	ProtectedBranch(ctx context.Context, repo *domain.Repo, branch string) (bool, error)
}

// Config has what a Service needs.
type Config struct {
	Store    domain.Store
	Files    domain.RevisionFiles
	Sources  domain.RevisionSources
	Repos    domain.GitRepositories
	Branches Branches
	// FortID is the lasting ID of this Fort. Without one, nothing can be transferred.
	FortID string
	// Recipients maps each Fort that offers may be made to, to the identity of its Combine
	// here.
	Recipients map[string]string
	Limits     domain.TransferLimits
	// Now is time.Now if nil.
	Now func() time.Time
}

// Service makes offers, and imports and promotes those of others.
type Service struct {
	cfg   Config
	locks keyLocks
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{cfg: cfg}
}

type contextKey struct{}

// WithContext returns ctx with s.
func WithContext(ctx context.Context, s *Service) context.Context {
	return context.WithValue(ctx, contextKey{}, s)
}

// FromContext returns the Service in ctx, or nil.
func FromContext(ctx context.Context) *Service {
	s, _ := ctx.Value(contextKey{}).(*Service)
	return s
}

// now returns the time in the precision that is stored.
func (s *Service) now() time.Time { return s.cfg.Now().UTC().Truncate(time.Millisecond) }

// Limits returns the limits of bundles.
func (s *Service) Limits() domain.TransferLimits { return s.cfg.Limits }

// Recover removes what calls left that were cut off. Call it once, before the first other
// call.
func (s *Service) Recover(ctx context.Context) error {
	return errors.Join(s.cfg.Files.Clean(), s.removeBundles(ctx, true))
}

// removeBundles deletes the bundles that nobody may fetch any more, and with orphans also
// those without an offer.
func (s *Service) removeBundles(ctx context.Context, orphans bool) error {
	ids, err := s.cfg.Files.OfferIDs()
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		o, err := s.cfg.Store.GetRevisionOffer(ctx, id)
		switch {
		case errors.Is(err, domain.ErrNotFound) && orphans,
			err == nil && o.StatusAt(s.now()) != domain.OfferActive:
			errs = append(errs, s.cfg.Files.RemoveOffer(id))
		case err != nil && !errors.Is(err, domain.ErrNotFound):
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// keyLocks makes calls about the same thing wait for each other.
type keyLocks struct {
	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	held chan struct{}
	uses int
}

func (k *keyLocks) lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*keyLock{}
	}
	l := k.locks[key]
	if l == nil {
		l = &keyLock{held: make(chan struct{}, 1)}
		k.locks[key] = l
	}
	l.uses++
	k.mu.Unlock()
	leave := func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if l.uses--; l.uses == 0 {
			delete(k.locks, key)
		}
	}
	select {
	case l.held <- struct{}{}:
		return func() { <-l.held; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

func refuse(reason domain.TransferReason, field string) error {
	return domain.RefuseTransfer(reason, field)
}

func conflict(importID string) error {
	return &domain.TransferError{Reason: domain.TransferConflict, ImportID: importID}
}

type fieldRule struct {
	field string
	ok    bool
}

// firstBroken refuses the first field that breaks its rule.
func firstBroken(rules ...fieldRule) error {
	for _, r := range rules {
		if !r.ok {
			return refuse(domain.TransferInvalidRequest, r.field)
		}
	}
	return nil
}

func validKey(s string) bool { return s != "" && len(s) <= maxKey }

// validID also refuses what would be another path in a URL.
func validID(s string) bool {
	return s != "" && len(s) <= maxID && s != "." && s != ".." && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '/' || r == '\\' })
}

// digest identifies the content of a request.
func digest(fields ...string) string {
	b, _ := json.Marshal(fields) // can't fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newID(prefix string) string { return prefix + strings.ReplaceAll(uuid.NewString(), "-", "") }

// errTaken rolls back a call that another one was faster than.
var errTaken = errors.New("another call was faster")

// Caller is who asks.
type Caller struct {
	// ID tells callers apart, for idempotency keys and pages.
	ID string
	// Principal is the identity that the credential proves, never a name that its holder
	// may have picked.
	Principal string
}

// OfferRequest asks to offer a revision.
type OfferRequest struct {
	Key                                       string
	TargetFortID, TargetRepoID, PeerPrincipal string
	BaseSHA, HeadSHA                          string
	// ExpiresAt is zero for the default.
	ExpiresAt time.Time
}

func (r OfferRequest) check() error {
	return firstBroken(
		fieldRule{"idempotency_key", validKey(r.Key)}, fieldRule{"target_fort_id", validID(r.TargetFortID)},
		fieldRule{"target_repo_id", validID(r.TargetRepoID)}, fieldRule{"peer_principal", r.PeerPrincipal != "" && len(r.PeerPrincipal) <= maxID},
		fieldRule{"base_sha", fullCommit.MatchString(r.BaseSHA)}, fieldRule{"head_sha", fullCommit.MatchString(r.HeadSHA)},
	)
}

func (r OfferRequest) digest() string {
	var expires string
	if !r.ExpiresAt.IsZero() {
		expires = r.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return digest(r.TargetFortID, r.TargetRepoID, r.PeerPrincipal, r.BaseSHA, r.HeadSHA, expires)
}

// CreateOffer makes an offer, or returns the one that the same call made before. created
// says which.
func (s *Service) CreateOffer(ctx context.Context, by Caller, repo *domain.Repo, req OfferRequest) (offer *domain.RevisionOffer, created bool, err error) {
	if err := req.check(); err != nil {
		return nil, false, err
	}
	unlock, err := s.locks.lock(ctx, "offer "+digest(by.ID, strconv.FormatInt(repo.ID, 10), req.Key))
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	call := domain.TransferCall{Kind: domain.TransferCallOffer, CallerID: by.ID, RepoID: repo.ID, Key: req.Key, Request: req.digest()}
	replay := func() (*domain.RevisionOffer, error) {
		earlier, err := s.cfg.Store.GetTransferCall(ctx, call.Kind, by.ID, repo.ID, req.Key)
		if err != nil {
			return nil, err
		}
		if earlier.Request != call.Request {
			return nil, conflict("")
		}
		return s.cfg.Store.GetRevisionOffer(ctx, earlier.ResultID)
	}
	if offer, err = replay(); !errors.Is(err, domain.ErrNotFound) {
		return offer, false, err
	}

	now := s.now()
	expires := now.Add(defaultLifetime)
	if !req.ExpiresAt.IsZero() {
		expires = req.ExpiresAt.UTC()
	}
	if !expires.After(now) || expires.After(now.Add(maxLifetime)) {
		return nil, false, refuse(domain.TransferInvalidRequest, "expires_at")
	}
	if principal, ok := s.cfg.Recipients[req.TargetFortID]; !ok || s.cfg.FortID == "" || principal != req.PeerPrincipal {
		return nil, false, refuse(domain.TransferPeerUnconfigured, "")
	}
	if req.BaseSHA == req.HeadSHA {
		return nil, false, refuse(domain.TransferEmptyRange, "")
	}

	id := newID("rof_")
	b, err := s.cfg.Files.MakeOffer(ctx, repo.Name, id, req.BaseSHA, req.HeadSHA, s.cfg.Limits)
	if err == nil {
		err = b.Check(req.BaseSHA, req.HeadSHA, s.cfg.Limits)
	}
	if err != nil {
		return nil, false, errors.Join(err, s.cfg.Files.RemoveOffer(id))
	}
	offer = &domain.RevisionOffer{
		TransferRevision: domain.TransferRevision{
			OfferID: id, SourceFortID: s.cfg.FortID, SourceRepoID: RepoID(repo), TargetFortID: req.TargetFortID, TargetRepoID: req.TargetRepoID,
			PeerPrincipal: req.PeerPrincipal, BaseSHA: req.BaseSHA, HeadSHA: req.HeadSHA, HeadTree: b.Commits[len(b.Commits)-1].Tree, Commits: b.CommitSHAs(),
			BundleSHA256: b.SHA256, BundleSize: b.Size, DecompressedBytes: b.DecompressedBytes, ObjectCount: b.ObjectCount,
		},
		RepoID: repo.ID, IdempotencyKey: req.Key, CreatedAt: now, ExpiresAt: expires.Truncate(time.Millisecond),
	}
	call.ResultID = id
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.AddRevisionOffer(ctx, offer); err != nil {
			return err
		}
		return addCall(ctx, tx, call)
	})
	if err != nil {
		removed := s.cfg.Files.RemoveOffer(id)
		if errors.Is(err, errTaken) { // by another server
			offer, err = replay()
			return offer, false, errors.Join(err, removed)
		}
		return nil, false, errors.Join(err, removed)
	}
	if err := s.removeBundles(ctx, false); err != nil {
		log.FromContext(ctx).Warn("cannot remove the bundles of old offers", "err", err)
	}
	return offer, true, nil
}

// RepoID returns the immutable ID of a repository for other Forts.
func RepoID(repo *domain.Repo) string { return strconv.FormatInt(repo.ID, 10) }

func addCall(ctx context.Context, tx domain.Store, call domain.TransferCall) error {
	ok, err := tx.AddTransferCall(ctx, call)
	if err == nil && !ok {
		err = errTaken
	}
	return err
}

// Offer returns an offer and its repository. An offer ends with its repository.
func (s *Service) Offer(ctx context.Context, id string) (*domain.RevisionOffer, *domain.Repo, error) {
	o, err := s.cfg.Store.GetRevisionOffer(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil, refuse(domain.TransferOfferNotFound, "")
	}
	if err != nil {
		return nil, nil, err
	}
	repo, err := s.cfg.Store.GetRepoByID(ctx, o.RepoID)
	if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrRepoNotFound) {
		return nil, nil, refuse(domain.TransferOfferNotFound, "")
	}
	return o, repo, err
}

// Status returns the state of an own offer now.
func (s *Service) Status(o *domain.RevisionOffer) domain.OfferStatus { return o.StatusAt(s.now()) }

// OpenBundle returns the bundle of an active offer. The caller must be its peer.
func (s *Service) OpenBundle(o *domain.RevisionOffer) (io.ReadCloser, error) {
	if s.Status(o) != domain.OfferActive {
		return nil, refuse(domain.TransferOfferNotFound, "")
	}
	r, err := s.cfg.Files.OpenOffer(o.OfferID)
	if errors.Is(err, domain.ErrNotFound) { // revoked just now
		return nil, refuse(domain.TransferOfferNotFound, "")
	}
	return r, err
}

// Revoke ends an offer for good and deletes its bundle.
func (s *Service) Revoke(ctx context.Context, id string) (*domain.RevisionOffer, error) {
	if err := s.cfg.Store.RevokeRevisionOffer(ctx, id, s.now()); err != nil {
		return nil, err
	}
	if err := s.cfg.Files.RemoveOffer(id); err != nil {
		return nil, fmt.Errorf("delete the bundle of a revoked offer: %w", err)
	}
	return s.cfg.Store.GetRevisionOffer(ctx, id)
}
