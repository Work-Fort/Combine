package transfers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"charm.land/log/v2"

	"github.com/Work-Fort/Combine/internal/domain"
)

// ImportRequest asks to import an offer.
type ImportRequest struct {
	Key, SourceFortID, OfferID string
	// BaseRef is the full name of a local branch.
	BaseRef               string
	BundleSHA256, HeadSHA string
}

// Check refuses a request with a field that breaks its rule.
func (r ImportRequest) Check() error {
	branch, isBranch := strings.CutPrefix(r.BaseRef, headsPrefix)
	return firstBroken(
		fieldRule{"source_fort_id", validID(r.SourceFortID)}, fieldRule{"offer_id", validID(r.OfferID)},
		fieldRule{"approved_base_ref", isBranch && validBranch(branch)}, fieldRule{"expected_bundle_sha256", fullSHA256.MatchString(r.BundleSHA256)},
		fieldRule{"expected_head_sha", fullCommit.MatchString(r.HeadSHA)}, fieldRule{"idempotency_key", validKey(r.Key)},
	)
}

func validBranch(name string) bool { return len(name) <= maxBranch && !badBranch.MatchString(name) }

func (r ImportRequest) digest() string {
	return digest(r.SourceFortID, r.OfferID, r.BaseRef, r.BundleSHA256, r.HeadSHA)
}

// Receive stores an uploaded bundle in isolation, for Import. Discard it afterwards.
func (s *Service) Receive(ctx context.Context, r io.Reader) (*domain.ReceivedBundle, error) {
	return s.cfg.Files.Receive(ctx, r, s.cfg.Limits.BundleBytes)
}

// Discard deletes an uploaded bundle.
func (s *Service) Discard(ctx context.Context, b *domain.ReceivedBundle) {
	if err := s.cfg.Files.Discard(b); err != nil {
		log.FromContext(ctx).Warn("cannot delete an uploaded bundle", "err", err)
	}
}

// Import puts the commits of an offer into quarantine, or returns the receipt that is there
// already. created says which. Nothing else in the repository changes.
func (s *Service) Import(ctx context.Context, by Caller, repo *domain.Repo, req ImportRequest, b *domain.ReceivedBundle) (receipt *domain.RevisionImport, created bool, err error) {
	if err := req.Check(); err != nil {
		return nil, false, err
	}
	if b.SHA256 != req.BundleSHA256 {
		return nil, false, refuse(domain.TransferDigestMismatch, "")
	}
	// Two offers can be of the same revision, so all imports of a repository wait.
	unlock, err := s.locks.lock(ctx, "import "+RepoID(repo))
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	for range 2 {
		receipt, created, err = s.importOnce(ctx, by, repo, req, b)
		if !errors.Is(err, errTaken) { // by another server, which has the answer now
			break
		}
	}
	return receipt, created, err
}

func (s *Service) importOnce(ctx context.Context, by Caller, repo *domain.Repo, req ImportRequest, b *domain.ReceivedBundle) (*domain.RevisionImport, bool, error) {
	call := domain.TransferCall{Kind: domain.TransferCallImport, CallerID: by.ID, RepoID: repo.ID, Key: req.Key, Request: req.digest()}
	if earlier, err := s.earlierImport(ctx, repo, req, call); err != nil || earlier != nil {
		return earlier, false, err
	}
	offer, err := s.confirm(ctx, repo, req, b)
	if err != nil {
		return nil, false, err
	}
	switch same, err := s.cfg.Store.FindRevisionImport(ctx, repo.ID, offer.TransferRevision); {
	case err == nil:
		return nil, false, conflict(same.ID)
	case !errors.Is(err, domain.ErrNotFound):
		return nil, false, err
	}
	if err := s.checkBase(ctx, repo, req.BaseRef, offer.BaseSHA); err != nil {
		return nil, false, err
	}
	found, err := s.cfg.Files.Inspect(ctx, repo.Name, b, offer.BaseSHA, offer.HeadSHA, s.cfg.Limits)
	if err == nil {
		err = found.Check(offer.BaseSHA, offer.HeadSHA, s.cfg.Limits)
	}
	if err != nil {
		return nil, false, err
	}
	for _, f := range []fieldRule{
		{"head_tree_sha", offer.HeadTree == found.Commits[len(found.Commits)-1].Tree},
		{"commit_shas", slices.Equal(offer.Commits, found.CommitSHAs())},
		{"decompressed_bytes", offer.DecompressedBytes == found.DecompressedBytes},
		{"object_count", offer.ObjectCount == found.ObjectCount},
	} {
		if !f.ok {
			return nil, false, refuse(domain.TransferSourceMismatch, f.field)
		}
	}

	if err := s.removeCutOff(ctx, repo.ID); err != nil {
		return nil, false, err
	}
	i := &domain.RevisionImport{ID: newID("rim_"), RepoID: repo.ID, TransferRevision: offer.TransferRevision, ImportedAt: s.now()}
	if err = s.cfg.Files.Quarantine(ctx, b, repo.ID, i.ID, i.HeadSHA); err == nil {
		call.ResultID = i.ID
		err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
			ok, err := tx.AddRevisionImport(ctx, i)
			if err == nil && !ok {
				err = errTaken
			}
			if err != nil {
				return err
			}
			return addCall(ctx, tx, call)
		})
	}
	if err != nil {
		// A commit can fail and still have been made, so look before deleting.
		if _, missing := s.cfg.Store.GetRevisionImport(context.WithoutCancel(ctx), repo.ID, i.ID); errors.Is(missing, domain.ErrNotFound) {
			err = errors.Join(err, s.cfg.Files.RemoveQuarantined(repo.ID, i.ID))
		}
		return nil, false, err
	}
	return i, true, nil
}

// earlierImport returns the receipt that answers a call without asking the source, or nil.
func (s *Service) earlierImport(ctx context.Context, repo *domain.Repo, req ImportRequest, call domain.TransferCall) (*domain.RevisionImport, error) {
	switch earlier, err := s.cfg.Store.GetTransferCall(ctx, call.Kind, call.CallerID, repo.ID, call.Key); {
	case err == nil && earlier.Request != call.Request:
		return nil, conflict(earlier.ResultID)
	case err == nil:
		return s.cfg.Store.GetRevisionImport(ctx, repo.ID, earlier.ResultID)
	case !errors.Is(err, domain.ErrNotFound):
		return nil, err
	}
	i, err := s.cfg.Store.FindRevisionImportByOffer(ctx, repo.ID, req.SourceFortID, req.OfferID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if i.BundleSHA256 != req.BundleSHA256 || i.HeadSHA != req.HeadSHA {
		return nil, conflict(i.ID)
	}
	call.ResultID = i.ID
	return i, addCall(ctx, s.cfg.Store, call)
}

// confirm asks the source for the offer and compares it with what Combine knows.
func (s *Service) confirm(ctx context.Context, repo *domain.Repo, req ImportRequest, b *domain.ReceivedBundle) (*domain.RevisionOffer, error) {
	principal, err := s.cfg.Sources.Principal(req.SourceFortID)
	if errors.Is(err, domain.ErrTransferPeer) || err == nil && s.cfg.FortID == "" {
		return nil, refuse(domain.TransferPeerUnconfigured, "")
	}
	if err != nil {
		return nil, err
	}
	o, err := s.cfg.Sources.Offer(ctx, req.SourceFortID, req.OfferID)
	switch {
	case errors.Is(err, domain.ErrTransferPeer):
		return nil, refuse(domain.TransferPeerUnconfigured, "")
	case errors.Is(err, domain.ErrNotFound):
		return nil, refuse(domain.TransferOfferNotFound, "")
	case err != nil:
		return nil, &domain.TransferError{Reason: domain.TransferSourceUnavailable, Cause: err}
	}
	source, recipient := domain.TransferSourceMismatch, domain.TransferRecipientMismatch
	for _, c := range []struct {
		ok     bool
		reason domain.TransferReason
		field  string
	}{
		{o.OfferID == req.OfferID, source, "offer_id"},
		{o.SourceFortID == req.SourceFortID, source, "source_fort_id"},
		{o.SourceRepoID != "", source, "source_repo_id"},
		{o.TargetFortID == s.cfg.FortID, recipient, "target_fort_id"},
		{o.TargetRepoID == RepoID(repo), recipient, "target_repo_id"},
		{o.PeerPrincipal == principal, recipient, "peer_principal"},
		{o.Status != domain.OfferRevoked, domain.TransferOfferRevoked, ""},
		{o.Status != domain.OfferExpired && o.ExpiresAt.After(s.now()), domain.TransferOfferExpired, ""},
		{o.Status == domain.OfferActive, source, "status"},
		{o.HeadSHA == req.HeadSHA, source, "head_sha"},
		{fullCommit.MatchString(o.BaseSHA), source, "base_sha"},
		{o.BundleSHA256 == b.SHA256 && o.BundleSize == b.Size, domain.TransferDigestMismatch, ""},
	} {
		if !c.ok {
			return nil, refuse(c.reason, c.field)
		}
	}
	return o, nil
}

// checkBase refuses a base that isn't in an approved branch.
func (s *Service) checkBase(ctx context.Context, repo *domain.Repo, ref, base string) error {
	no := refuse(domain.TransferBaseNotApproved, "")
	r, err := s.cfg.Repos.Open(repo.Name)
	if err != nil {
		return err
	}
	tip, err := r.RefID(ref)
	if errors.Is(err, domain.ErrReferenceNotExist) {
		return no
	}
	if err != nil {
		return err
	}
	if ok, err := s.cfg.Branches.ApprovedTransferBase(ctx, repo, strings.TrimPrefix(ref, headsPrefix)); err != nil {
		return err
	} else if !ok || !r.HasCommit(ctx, base) {
		return no
	}
	if ok, err := r.IsAncestor(ctx, base, tip); err != nil {
		return err
	} else if !ok {
		return no
	}
	return nil
}

// removeCutOff deletes quarantined objects without a receipt, which an import left that was
// cut off. No other import of the repository runs.
func (s *Service) removeCutOff(ctx context.Context, repoID int64) error {
	ids, err := s.cfg.Files.QuarantinedIDs(repoID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		_, err := s.cfg.Store.GetRevisionImport(ctx, repoID, id)
		if errors.Is(err, domain.ErrNotFound) {
			err = s.cfg.Files.RemoveQuarantined(repoID, id)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Get returns the receipt of an import.
func (s *Service) Get(ctx context.Context, repo *domain.Repo, id string) (*domain.RevisionImport, error) {
	i, err := s.cfg.Store.GetRevisionImport(ctx, repo.ID, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, refuse(domain.TransferImportNotFound, "")
	}
	return i, err
}

const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// Page is which part of a list to return. Size 0 means the default.
type Page struct {
	Size  int
	Token string
}

// pageToken says where a page starts. It gives no access.
type pageToken struct {
	List string `json:"l"`
	At   int64  `json:"t"`
	ID   string `json:"i"`
}

// List returns the imports of a repository, and the token of the next page.
func (s *Service) List(ctx context.Context, by Caller, repo *domain.Repo, page Page) ([]*domain.RevisionImport, string, error) {
	size := page.Size
	switch {
	case size < 0:
		return nil, "", refuse(domain.TransferInvalidRequest, "page_size")
	case size == 0:
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	list := digest(by.ID, RepoID(repo))
	var after *domain.RevisionImportPosition
	if page.Token != "" {
		var t pageToken
		b, err := base64.RawURLEncoding.DecodeString(page.Token)
		if err != nil || json.Unmarshal(b, &t) != nil || t.List != list || t.ID == "" {
			return nil, "", refuse(domain.TransferInvalidRequest, "page_token")
		}
		after = &domain.RevisionImportPosition{ImportedAt: time.UnixMilli(t.At).UTC(), ID: t.ID}
	}
	found, err := s.cfg.Store.ListRevisionImports(ctx, repo.ID, after, size+1) // one more, to see if there are more
	if err != nil || len(found) <= size {
		return found, "", err
	}
	found = found[:size]
	last := found[size-1]
	next, err := json.Marshal(pageToken{list, last.ImportedAt.UnixMilli(), last.ID})
	return found, base64.RawURLEncoding.EncodeToString(next), err
}

// Promote shows an import on a new branch, and does nothing else: it runs no hook, CI or
// webhook, and never moves a branch.
func (s *Service) Promote(ctx context.Context, by Caller, repo *domain.Repo, importID, branch, head string) (*domain.RevisionImport, error) {
	if err := firstBroken(fieldRule{"target_branch", validBranch(branch)}, fieldRule{"expected_head_sha", fullCommit.MatchString(head)}); err != nil {
		return nil, err
	}
	unlock, err := s.locks.lock(ctx, "import "+RepoID(repo))
	if err != nil {
		return nil, err
	}
	defer unlock()
	i, err := s.Get(ctx, repo, importID)
	if err != nil {
		return nil, err
	}
	if protected, err := s.cfg.Branches.ProtectedBranch(ctx, repo, branch); err != nil {
		return nil, err
	} else if protected {
		return nil, refuse(domain.TransferTrunkForbidden, "")
	}
	if head != i.HeadSHA {
		return nil, conflict("")
	}
	r, err := s.cfg.Repos.Open(repo.Name)
	if err != nil {
		return nil, err
	}
	at := func(branch string) (string, error) {
		id, err := r.RefID(headsPrefix + branch)
		if errors.Is(err, domain.ErrReferenceNotExist) {
			return "", nil
		}
		return id, err
	}
	if !i.Promoted && i.Promotion.Branch != "" && i.Promotion.Branch != branch {
		// An earlier call was cut off. If it made its branch, it counts.
		tip, err := at(i.Promotion.Branch)
		if err != nil {
			return nil, err
		}
		if tip == i.HeadSHA {
			if _, err := s.cfg.Store.SetRevisionImportPromotion(ctx, repo.ID, i.ID, i.Promotion, true); err != nil {
				return nil, err
			}
			i.Promoted = true
		}
	}
	if i.Promoted {
		if i.Promotion.Branch != branch {
			return nil, refuse(domain.TransferAlreadyPromoted, "")
		}
		return i, nil
	}
	if tip, err := at(branch); err != nil {
		return nil, err
	} else if tip != "" && tip != i.HeadSHA {
		return nil, conflict("")
	}

	i.Promotion = domain.Promotion{Branch: branch, By: by.Principal, At: s.now()}
	save := func(ctx context.Context, done bool) error {
		ok, err := s.cfg.Store.SetRevisionImportPromotion(ctx, repo.ID, i.ID, i.Promotion, done)
		if err == nil && !ok {
			err = fmt.Errorf("import %s was promoted by another server", i.ID)
		}
		return err
	}
	if err := save(ctx, false); err != nil {
		return nil, err
	}
	err = s.cfg.Files.PromoteImport(ctx, repo.ID, i.ID, repo.Name, branch, i.HeadSHA)
	if errors.Is(err, domain.ErrRefConflict) {
		return nil, conflict("")
	}
	if err != nil {
		return nil, err
	}
	if err := save(context.WithoutCancel(ctx), true); err != nil {
		return nil, err
	}
	i.Promoted = true
	return i, nil
}
