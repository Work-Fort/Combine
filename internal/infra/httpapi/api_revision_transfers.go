package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/transfers"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// maxTransferRequest bounds the JSON of a call.
	maxTransferRequest = 64 << 10
	offerPath          = "/api/v1/revision-offers/"
	bundleSuffix       = "/bundle"
	gitBundleType      = "application/x-git-bundle"
)

// registerRevisionTransferRoutes registers the routes of
// combine/v1/revision_transfer.proto. All answer refused calls with a RevisionTransferError,
// also without a sign-in, so they have their own middleware. They come before the other
// repository routes, whose names are greedy.
func registerRevisionTransferRoutes(router *mux.Router, httpAuth *HTTPAuth) {
	handle := func(method, path, action string, h func(*transferCall) error, query ...string) {
		router.Handle(path, httpAuth.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := &transferCall{w: w, r: r, ctx: r.Context(), action: action, query: query}
			if err := c.start(); err != nil {
				c.refuse(err)
			} else if err := h(c); err != nil {
				c.refuse(err)
			}
		}), func(w http.ResponseWriter, r *http.Request, status int, _ string) {
			c := &transferCall{w: w, r: r, ctx: r.Context(), action: action}
			switch status {
			case http.StatusInternalServerError:
				c.refuse(errors.New("cannot check the credential"))
			case http.StatusForbidden: // the name belongs to somebody else
				c.refuse(errTransferPermission)
			default:
				c.refuse(errTransferSignIn)
			}
		})).Methods(method)
	}
	const repo = "/api/v1/repos/{repo:.+}"
	handle(http.MethodPost, repo+"/revision-offers", "offer", handleCreateOffer)
	handle(http.MethodGet, offerPath+"{offer_id}", "read_offer", handleGetOffer)
	handle(http.MethodGet, offerPath+"{offer_id}"+bundleSuffix, "read_bundle", handleGetOfferBundle)
	handle(http.MethodPost, offerPath+"{offer_id}/revoke", "revoke", handleRevokeOffer)
	handle(http.MethodPost, repo+"/revision-imports/{import_id}/promote", "promote", handlePromoteImport)
	handle(http.MethodPost, repo+"/revision-imports", "import", handleImportRevision)
	handle(http.MethodGet, repo+"/revision-imports/{import_id}", "read_import", handleGetRevisionImport)
	handle(http.MethodGet, repo+"/revision-imports", "list_imports", handleListImports, "page_size", "page_token")
}

// transferBundleHandler keeps the bytes and length of a Git bundle as they are, which
// compressing the answer would change.
func transferBundleHandler(plain, compressed http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, offerPath) && strings.HasSuffix(r.URL.Path, bundleSuffix) {
			plain.ServeHTTP(w, r)
			return
		}
		compressed.ServeHTTP(w, r)
	})
}

// Refusals that only this adapter gives.
const (
	transferSignIn           domain.TransferReason = "unauthenticated"
	transferPermissionDenied domain.TransferReason = "permission_denied"
	transferRepoNotFound     domain.TransferReason = "repository_not_found"
)

var (
	errTransferSignIn     = domain.RefuseTransfer(transferSignIn, "")
	errTransferPermission = domain.RefuseTransfer(transferPermissionDenied, "")
	errTransferRepo       = domain.RefuseTransfer(transferRepoNotFound, "")
	errTransferOffer      = domain.RefuseTransfer(domain.TransferOfferNotFound, "")
)

type transferRefusal struct {
	code    combinev1.RevisionTransferErrorCode
	status  int
	message string
}

var transferRefusals = map[domain.TransferReason]transferRefusal{
	domain.TransferInvalidRequest:         {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_INVALID_REQUEST, http.StatusBadRequest, "The request is not valid."},
	transferSignIn:                        {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_UNAUTHENTICATED, http.StatusUnauthorized, "Sign in first."},
	transferPermissionDenied:              {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_PERMISSION_DENIED, http.StatusForbidden, "Permission denied."},
	domain.TransferOfferNotFound:          {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_OFFER_NOT_FOUND, http.StatusNotFound, "Offer not found."},
	domain.TransferOfferRevoked:           {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_OFFER_REVOKED, http.StatusGone, "Offer revoked."},
	domain.TransferOfferExpired:           {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_OFFER_EXPIRED, http.StatusGone, "Offer expired."},
	domain.TransferPeerUnconfigured:       {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_PEER_UNCONFIGURED, http.StatusUnprocessableEntity, "Peer unconfigured."},
	domain.TransferSourceUnavailable:      {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_SOURCE_UNAVAILABLE, http.StatusServiceUnavailable, "Source unavailable."},
	domain.TransferSourceMismatch:         {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_SOURCE_MISMATCH, http.StatusUnprocessableEntity, "Source mismatch."},
	domain.TransferRecipientMismatch:      {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_RECIPIENT_MISMATCH, http.StatusUnprocessableEntity, "Recipient mismatch."},
	domain.TransferBaseNotApproved:        {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_BASE_NOT_APPROVED, http.StatusUnprocessableEntity, "Base not approved."},
	domain.TransferNonLinearHistory:       {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_NON_LINEAR_HISTORY, http.StatusUnprocessableEntity, "Non linear history."},
	domain.TransferEmptyRange:             {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_EMPTY_RANGE, http.StatusUnprocessableEntity, "Empty range."},
	domain.TransferExtraRefs:              {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_EXTRA_REFS, http.StatusUnprocessableEntity, "Extra refs."},
	domain.TransferUnexpectedPrerequisite: {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_UNEXPECTED_PREREQUISITE, http.StatusUnprocessableEntity, "Unexpected prerequisite."},
	domain.TransferUnexpectedObjects:      {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_UNEXPECTED_OBJECTS, http.StatusUnprocessableEntity, "Unexpected objects."},
	domain.TransferUnsafeContent:          {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_UNSAFE_CONTENT, http.StatusUnprocessableEntity, "Unsafe content."},
	domain.TransferLimitExceeded:          {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_LIMIT_EXCEEDED, http.StatusRequestEntityTooLarge, "Limit exceeded."},
	domain.TransferDigestMismatch:         {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_DIGEST_MISMATCH, http.StatusUnprocessableEntity, "Digest mismatch."},
	domain.TransferConflict:               {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_CONFLICT, http.StatusConflict, "Conflict."},
	domain.TransferTrunkForbidden:         {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_TRUNK_FORBIDDEN, http.StatusForbidden, "Trunk forbidden."},
	domain.TransferAlreadyPromoted:        {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_ALREADY_PROMOTED, http.StatusConflict, "Already promoted."},
	transferRepoNotFound:                  {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_REPOSITORY_NOT_FOUND, http.StatusNotFound, "Repository not found."},
	domain.TransferImportNotFound:         {combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_IMPORT_NOT_FOUND, http.StatusNotFound, "Import not found."},
}

var internalTransferRefusal = transferRefusal{combinev1.RevisionTransferErrorCode_REVISION_TRANSFER_ERROR_CODE_INTERNAL, http.StatusInternalServerError, "Internal."}

// transferCall is one call of a signed-in caller.
type transferCall struct {
	w      http.ResponseWriter
	r      *http.Request
	ctx    context.Context
	action string
	query  []string

	who     domain.Caller
	by      transfers.Caller
	service *transfers.Service
	// repo is set once the caller may know of it.
	repo *domain.Repo
}

func (c *transferCall) start() error {
	who, ok := domain.CallerFromContext(c.ctx)
	if !ok {
		return errTransferSignIn
	}
	if c.service = transfers.FromContext(c.ctx); c.service == nil {
		return errors.New("revision transfers are not set up")
	}
	// The principal and the subject are proven. A username may be chosen by its holder.
	principal := who.Principal.ID
	if principal == "" {
		principal = who.Subject
	}
	c.who, c.by = who, transfers.Caller{ID: who.AuthMethod + ":" + who.Subject, Principal: principal}
	return nil
}

// can reports whether a rule gives the caller a right. Unlike elsewhere, nobody has any
// without a policy: these rights must be given by name. If nobody can say, the call fails.
func (c *transferCall) can(capability, repo string) (bool, error) {
	if policy.ActiveFromContext(c.ctx) == nil {
		return false, nil
	}
	return decide(c.ctx, capability, repo, "")
}

func (c *transferCall) canAny(repo string, capabilities ...string) (bool, error) {
	for _, capability := range capabilities {
		if may, err := c.can(capability, repo); may || err != nil {
			return may, err
		}
	}
	return false, nil
}

// openRepo finds the repository in the path, for a caller with one of allowed there. Others
// learn of the repository only if they may see it anyway.
func (c *transferCall) openRepo(allowed ...string) error {
	name, ok := policyRepoName(mux.Vars(c.r)["repo"])
	if !ok {
		return errTransferRepo
	}
	may, err := c.canAny(name, allowed...)
	if err != nil {
		return err
	}
	if !may {
		sees, err := c.canAny(name, "repo:read", policy.CapTransferOffer, policy.CapTransferImport, policy.CapTransferPromote)
		if err != nil {
			return err
		}
		if !sees {
			return errTransferRepo
		}
	}
	repo, err := domain.StoreFromContext(c.ctx).GetRepoByName(c.ctx, name)
	if errors.Is(err, domain.ErrRepoNotFound) || errors.Is(err, domain.ErrNotFound) {
		return errTransferRepo
	}
	if err != nil {
		return err
	}
	if !may {
		return errTransferPermission
	}
	c.repo = repo
	return c.checkQuery()
}

func invalidTransfer(field string) error {
	return domain.RefuseTransfer(domain.TransferInvalidRequest, field)
}

func (c *transferCall) checkQuery() error {
	for name, values := range c.r.URL.Query() {
		if !slices.Contains(c.query, name) || len(values) != 1 {
			return invalidTransfer(name)
		}
	}
	return nil
}

// decodeTransfer reads a JSON request strictly.
func decodeTransfer(r io.Reader, m proto.Message, field string) error {
	body, err := io.ReadAll(io.LimitReader(r, maxTransferRequest+1))
	if err != nil || len(body) > maxTransferRequest {
		return invalidTransfer(field)
	}
	if members, err := unmarshalStrict(body, m); err != nil || members == nil {
		return invalidTransfer(field)
	}
	return nil
}

// audit logs what the caller did, or why it was refused.
func (c *transferCall) audit(result string, more ...any) {
	attrs := []any{
		"audit", "revision_transfer", "action", c.action, "result", result,
		"actor_id", c.who.Subject, "actor_name", c.who.Username, "auth_method", c.who.AuthMethod,
	}
	if c.repo != nil {
		attrs = append(attrs, "repo", c.repo.Name, "repo_id", c.repo.ID)
	}
	for _, name := range []string{"offer_id", "import_id"} {
		if id := mux.Vars(c.r)[name]; id != "" {
			attrs = append(attrs, name, id)
		}
	}
	log.FromContext(c.ctx).Info("revision transfer", append(attrs, more...)...)
}

func (c *transferCall) refuse(err error) {
	refusal, body := internalTransferRefusal, &combinev1.RevisionTransferError{}
	var refused *domain.TransferError
	if errors.As(err, &refused) {
		if known, ok := transferRefusals[refused.Reason]; ok {
			refusal, body.Field, body.ExistingImportId = known, refused.Field, refused.ImportID
		}
	}
	c.audit("refused", "status", refusal.status, "err", err)
	body.Code, body.Message = refusal.code, refusal.message
	c.answer(refusal.status, body)
}

func (c *transferCall) answer(status int, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		writeEncodeError(c.w, c.r, err)
		return
	}
	c.w.Header().Set("Cache-Control", "private, no-store")
	writeJSONBody(c.w, status, body)
}

func createdStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

var offerStatuses = map[domain.OfferStatus]combinev1.RevisionOfferStatus{
	domain.OfferActive:  combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_ACTIVE,
	domain.OfferRevoked: combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_REVOKED,
	domain.OfferExpired: combinev1.RevisionOfferStatus_REVISION_OFFER_STATUS_EXPIRED,
}

// offer returns an offer as the caller may see it: its peer never gets the idempotency key.
func (c *transferCall) offer(o *domain.RevisionOffer) *combinev1.RevisionOffer {
	out := &combinev1.RevisionOffer{
		OfferId: o.OfferID, SourceFortId: o.SourceFortID, SourceRepoId: o.SourceRepoID, TargetFortId: o.TargetFortID, TargetRepoId: o.TargetRepoID,
		PeerPrincipal: o.PeerPrincipal, BaseSha: o.BaseSHA, HeadSha: o.HeadSHA, HeadTreeSha: o.HeadTree, CommitShas: o.Commits,
		BundleSha256: o.BundleSHA256, BundleSizeBytes: o.BundleSize, DecompressedBytes: o.DecompressedBytes, ObjectCount: int32(o.ObjectCount),
		Status: offerStatuses[c.service.Status(o)], CreatedAt: timestamppb.New(o.CreatedAt), ExpiresAt: timestamppb.New(o.ExpiresAt), RevokedAt: optionalTime(o.RevokedAt),
	}
	if c.by.Principal != o.PeerPrincipal {
		out.IdempotencyKey = o.IdempotencyKey
	}
	return out
}

func importToProto(i *domain.RevisionImport) *combinev1.RevisionImportReceipt {
	out := &combinev1.RevisionImportReceipt{
		ImportId: i.ID, SourceFortId: i.SourceFortID, SourceRepoId: i.SourceRepoID, TargetFortId: i.TargetFortID, TargetRepoId: i.TargetRepoID,
		OfferId: i.OfferID, PeerPrincipal: i.PeerPrincipal, BaseSha: i.BaseSHA, HeadSha: i.HeadSHA, HeadTreeSha: i.HeadTree, CommitShas: i.Commits,
		BundleSha256: i.BundleSHA256, BundleSizeBytes: i.BundleSize, DecompressedBytes: i.DecompressedBytes, ObjectCount: int32(i.ObjectCount),
		QuarantineRef: domain.QuarantineRef(i.ID), Status: combinev1.RevisionImportStatus_REVISION_IMPORT_STATUS_QUARANTINED, ImportedAt: timestamppb.New(i.ImportedAt),
	}
	if i.Promoted {
		out.Status = combinev1.RevisionImportStatus_REVISION_IMPORT_STATUS_PROMOTED
		out.PromotedAt, out.PromotedBranch, out.PromotedBy = timestamppb.New(i.Promotion.At), i.Promotion.Branch, i.Promotion.By
	}
	return out
}

func handleCreateOffer(c *transferCall) error {
	if err := c.openRepo(policy.CapTransferOffer); err != nil {
		return err
	}
	var req combinev1.CreateRevisionOfferRequest
	if err := decodeTransfer(c.r.Body, &req, "body"); err != nil {
		return err
	}
	var expires time.Time
	if t := req.GetExpiresAt(); t != nil {
		if expires = t.AsTime(); expires.IsZero() {
			return invalidTransfer("expires_at")
		}
	}
	o, created, err := c.service.CreateOffer(c.ctx, c.by, c.repo, transfers.OfferRequest{
		Key: req.GetIdempotencyKey(), TargetFortID: req.GetTargetFortId(), TargetRepoID: req.GetTargetRepoId(), PeerPrincipal: req.GetPeerPrincipal(),
		BaseSHA: req.GetBaseSha(), HeadSHA: req.GetHeadSha(), ExpiresAt: expires,
	})
	if err != nil {
		return err
	}
	c.audit("ok", "created", created, "offer_id", o.OfferID, "target_fort", o.TargetFortID, "target_repo_id", o.TargetRepoID, "base", o.BaseSHA, "head", o.HeadSHA)
	c.answer(createdStatus(created), c.offer(o))
	return nil
}

// openOffer finds the offer in the path. isPeer and isOfferer say why the caller may know of
// it; everyone else gets the same answer as for an offer that doesn't exist.
func (c *transferCall) openOffer() (o *domain.RevisionOffer, isPeer, isOfferer bool, err error) {
	o, repo, err := c.service.Offer(c.ctx, mux.Vars(c.r)["offer_id"])
	if err != nil {
		return nil, false, false, err
	}
	if c.by.Principal == o.PeerPrincipal {
		if isPeer, err = c.can(policy.CapTransferFetch, ""); err != nil {
			return nil, false, false, err
		}
	}
	if isOfferer, err = c.can(policy.CapTransferOffer, repo.Name); err != nil {
		return nil, false, false, err
	}
	if !isPeer && !isOfferer {
		return nil, false, false, errTransferOffer
	}
	return o, isPeer, isOfferer, c.checkQuery()
}

func handleGetOffer(c *transferCall) error {
	o, _, _, err := c.openOffer()
	if err != nil {
		return err
	}
	c.answer(http.StatusOK, c.offer(o))
	return nil
}

func handleGetOfferBundle(c *transferCall) error {
	o, isPeer, _, err := c.openOffer()
	if err != nil {
		return err
	}
	if !isPeer {
		return errTransferOffer
	}
	bundle, err := c.service.OpenBundle(o)
	if err != nil {
		return err
	}
	defer bundle.Close() //nolint:errcheck
	h := c.w.Header()
	h.Set("Content-Type", gitBundleType)
	h.Set("Content-Length", strconv.FormatInt(o.BundleSize, 10))
	h.Set("ETag", `"`+o.BundleSHA256+`"`)
	h.Set("Cache-Control", "private, no-store")
	c.w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(c.w, bundle); err != nil {
		c.audit("cut off", "err", err)
		return nil // the answer has begun
	}
	c.audit("ok")
	return nil
}

func handleRevokeOffer(c *transferCall) error {
	o, _, isOfferer, err := c.openOffer()
	if err != nil {
		return err
	}
	if !isOfferer {
		return errTransferOffer
	}
	if err := decodeTransfer(c.r.Body, &combinev1.RevokeRevisionOfferRequest{}, "body"); err != nil {
		return err
	}
	if o, err = c.service.Revoke(c.ctx, o.OfferID); err != nil {
		return err
	}
	c.audit("ok")
	c.answer(http.StatusOK, &combinev1.RevokeRevisionOfferResponse{Offer: c.offer(o)})
	return nil
}

// transferPart returns the next part of an import, which must have this name and type.
func transferPart(parts *multipart.Reader, name, contentType string) (io.Reader, error) {
	part, err := parts.NextRawPart()
	if err != nil {
		return nil, invalidTransfer(name)
	}
	kind, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || kind != contentType || part.FormName() != name || part.Header.Get("Content-Transfer-Encoding") != "" {
		return nil, invalidTransfer(name)
	}
	return part, nil
}

func handleImportRevision(c *transferCall) error {
	if err := c.openRepo(policy.CapTransferImport); err != nil {
		return err
	}
	parts, err := c.r.MultipartReader()
	if err != nil {
		return invalidTransfer("body")
	}
	part, err := transferPart(parts, "request", "application/json")
	if err != nil {
		return err
	}
	var in combinev1.ImportRevisionRequest
	if err := decodeTransfer(part, &in, "request"); err != nil {
		return err
	}
	req := transfers.ImportRequest{
		Key: in.GetIdempotencyKey(), SourceFortID: in.GetSourceFortId(), OfferID: in.GetOfferId(), BaseRef: in.GetApprovedBaseRef(),
		BundleSHA256: in.GetExpectedBundleSha256(), HeadSHA: in.GetExpectedHeadSha(),
	}
	if err := req.Check(); err != nil {
		return err
	}
	if part, err = transferPart(parts, "bundle", gitBundleType); err != nil {
		return err
	}
	upload := &uploadReader{r: part}
	bundle, err := c.service.Receive(c.ctx, upload)
	if err != nil {
		if upload.err != nil {
			return invalidTransfer("bundle") // the body ended early
		}
		return err
	}
	defer c.service.Discard(c.ctx, bundle)
	if _, err := parts.NextRawPart(); err != io.EOF {
		return invalidTransfer("body")
	}
	i, created, err := c.service.Import(c.ctx, c.by, c.repo, req, bundle)
	if err != nil {
		return err
	}
	c.audit("ok", "created", created, "import_id", i.ID, "source_fort", i.SourceFortID, "offer_id", i.OfferID, "base", i.BaseSHA, "head", i.HeadSHA)
	c.answer(createdStatus(created), importToProto(i))
	return nil
}

// uploadReader keeps the error of an upload, to tell it from a fault here.
type uploadReader struct {
	r   io.Reader
	err error
}

func (u *uploadReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	if err != nil && err != io.EOF {
		u.err = err
	}
	return n, err
}

func (c *transferCall) openRepoToRead() error {
	return c.openRepo("repo:read", policy.CapTransferImport, policy.CapTransferPromote)
}

func handleGetRevisionImport(c *transferCall) error {
	if err := c.openRepoToRead(); err != nil {
		return err
	}
	i, err := c.service.Get(c.ctx, c.repo, mux.Vars(c.r)["import_id"])
	if err != nil {
		return err
	}
	c.answer(http.StatusOK, importToProto(i))
	return nil
}

func handleListImports(c *transferCall) error {
	if err := c.openRepoToRead(); err != nil {
		return err
	}
	q := c.r.URL.Query()
	page := transfers.Page{Token: q.Get("page_token")}
	if s := q.Get("page_size"); s != "" {
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			return invalidTransfer("page_size")
		}
		page.Size = int(n)
	}
	found, next, err := c.service.List(c.ctx, c.by, c.repo, page)
	if err != nil {
		return err
	}
	c.answer(http.StatusOK, &combinev1.ListRevisionImportsResponse{Imports: protoList(found, importToProto), NextPageToken: next})
	return nil
}

func handlePromoteImport(c *transferCall) error {
	if err := c.openRepo(policy.CapTransferPromote); err != nil {
		return err
	}
	var req combinev1.PromoteRevisionImportRequest
	if err := decodeTransfer(c.r.Body, &req, "body"); err != nil {
		return err
	}
	i, err := c.service.Promote(c.ctx, c.by, c.repo, mux.Vars(c.r)["import_id"], req.GetTargetBranch(), req.GetExpectedHeadSha())
	if err != nil {
		return err
	}
	c.audit("ok", "branch", i.Promotion.Branch, "head", i.HeadSHA)
	c.answer(http.StatusOK, &combinev1.PromoteRevisionImportResponse{Receipt: importToProto(i)})
	return nil
}
