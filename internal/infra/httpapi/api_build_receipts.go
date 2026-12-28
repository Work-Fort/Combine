package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	factoryv1 "github.com/Work-Fort/Proto/gen/go/workfort/factory/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/gorilla/mux"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/policy"
	"github.com/Work-Fort/Combine/internal/app/receipts"
	"github.com/Work-Fort/Combine/internal/domain"
)

// maxReceiptBody bounds the body of a call to verify a build.
const maxReceiptBody = 64 << 10

// registerBuildReceiptRoutes registers the routes of combine/v1/build_receipt.proto, and
// those that show the container images of a repository in the messages of
// factory/v1/registry.proto. All answer refused calls with a BuildReceiptError, also
// without a sign-in, so they have their own middleware. They come before the other
// repository routes, whose names are greedy.
func registerBuildReceiptRoutes(router *mux.Router, httpAuth *HTTPAuth) {
	handle := func(method, path string, h func(http.ResponseWriter, *http.Request, *receiptCall)) {
		router.Handle("/api/v1/repos/{repo:.+}"+path, httpAuth.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c := newReceiptCall(w, r); c != nil {
				h(w, r, c)
			}
		}), refuseReceiptSignIn)).Methods(method)
	}
	handle(http.MethodPost, "/build-receipts/verify", handleVerifyBuild)
	handle(http.MethodGet, "/build-receipts/{receipt_id}", handleGetBuildReceipt)
	handle(http.MethodGet, "/build-receipts", handleListBuildReceipts)
	handle(http.MethodGet, "/image-repositories/{factory_id}/{image_repo_id}/images", handleListRepoImages)
	handle(http.MethodGet, "/image-repositories", handleListImageRepositories)
}

type receiptRefusal struct {
	code    combinev1.BuildReceiptErrorCode
	status  int
	message string
}

const (
	refusedArgument    = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_INVALID_ARGUMENT
	refusedSignIn      = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_UNAUTHENTICATED
	refusedPermission  = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_PERMISSION_DENIED
	refusedRepository  = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_REPOSITORY_NOT_FOUND
	refusedUnavailable = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_AUTHORIZATION_UNAVAILABLE
	refusedInternal    = combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_INTERNAL
)

var (
	signInRefusal      = receiptRefusal{refusedSignIn, http.StatusUnauthorized, "Sign in first."}
	permissionRefusal  = receiptRefusal{refusedPermission, http.StatusForbidden, "This needs " + policy.CapBuildReceiptVerify + " on the repository."}
	repositoryRefusal  = receiptRefusal{refusedRepository, http.StatusNotFound, "Repository not found."}
	unavailableRefusal = receiptRefusal{refusedUnavailable, http.StatusServiceUnavailable, "Your access can't be checked now. Try again later."}
	internalRefusal    = receiptRefusal{refusedInternal, http.StatusInternalServerError, "Internal error."}
)

var receiptRefusals = map[receipts.Reason]receiptRefusal{
	receipts.InvalidArgument:          {refusedArgument, http.StatusBadRequest, "A value is missing or not valid."},
	receipts.BuildNotFound:            {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_BUILD_NOT_FOUND, http.StatusNotFound, "Build not found."},
	receipts.ReceiptNotFound:          {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_RECEIPT_NOT_FOUND, http.StatusNotFound, "Receipt not found."},
	receipts.IdempotencyConflict:      {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_IDEMPOTENCY_CONFLICT, http.StatusConflict, "This idempotency_key was used for another request."},
	receipts.OutputConflict:           {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_OUTPUT_CONFLICT, http.StatusConflict, "This output has a receipt for another image."},
	receipts.AttemptMismatch:          {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_ATTEMPT_MISMATCH, http.StatusConflict, "This attempt isn't authorized or isn't the current one."},
	receipts.BuildNotDone:             {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_BUILD_NOT_DONE, http.StatusConflict, "The build hasn't succeeded."},
	receipts.EvidenceMissing:          {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_EVIDENCE_MISSING, http.StatusUnprocessableEntity, "A part of the evidence is missing."},
	receipts.EvidenceMismatch:         {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_EVIDENCE_MISMATCH, http.StatusUnprocessableEntity, "The evidence doesn't fit the build."},
	receipts.ImageNotFound:            {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_IMAGE_NOT_FOUND, http.StatusUnprocessableEntity, "The registry doesn't have the image."},
	receipts.AuthorizationUnavailable: unavailableRefusal,
	receipts.EvidenceUnavailable:      {combinev1.BuildReceiptErrorCode_BUILD_RECEIPT_ERROR_CODE_EVIDENCE_UNAVAILABLE, http.StatusServiceUnavailable, "The evidence can't be read now. Try again later."},
}

func (f receiptRefusal) write(w http.ResponseWriter, r *http.Request, field string) {
	writeWire(w, r, f.status, &combinev1.BuildReceiptError{Code: f.code, Message: f.message, Field: field})
}

func refuseReceiptSignIn(w http.ResponseWriter, r *http.Request, status int, message string) {
	switch status {
	case http.StatusUnauthorized:
		signInRefusal.write(w, r, "")
	case http.StatusForbidden: // The name of the caller is taken by somebody else.
		receiptRefusal{refusedSignIn, http.StatusUnauthorized, message}.write(w, r, "")
	default:
		internalRefusal.write(w, r, "")
	}
}

func writeReceiptError(w http.ResponseWriter, r *http.Request, err error) {
	var refused *receipts.Error
	if !errors.As(err, &refused) {
		log.FromContext(r.Context()).Error("build receipt call failed", "err", err)
		internalRefusal.write(w, r, "")
		return
	}
	if refused.Unwrap() != nil {
		log.FromContext(r.Context()).Warn("build receipt call failed", "err", err)
	}
	receiptRefusals[refused.Reason].write(w, r, refused.Field)
}

// writeWire answers with m as snake_case ProtoJSON. What a caller may see can change at
// any time, so nothing keeps it.
func writeWire(w http.ResponseWriter, r *http.Request, status int, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		writeEncodeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONBody(w, status, body)
}

// receiptCall is a call of somebody who may read the repository.
type receiptCall struct {
	receipts *receipts.Service
	repo     *domain.Repo
	by       receipts.Caller
}

// newReceiptCall answers the call itself and returns nil if the caller may not read the
// repository.
func newReceiptCall(w http.ResponseWriter, r *http.Request) *receiptCall {
	ctx := r.Context()
	who, ok := domain.CallerFromContext(ctx)
	if !ok {
		signInRefusal.write(w, r, "")
		return nil
	}
	name, ok := policyRepoName(mux.Vars(r)["repo"])
	if !ok {
		repositoryRefusal.write(w, r, "")
		return nil
	}
	if may, err := decide(ctx, "repo:read", name, ""); err != nil || !may {
		refuseUnless(w, r, err, repositoryRefusal)
		return nil
	}
	repo, err := domain.StoreFromContext(ctx).GetRepoByName(ctx, name)
	if errors.Is(err, domain.ErrRepoNotFound) {
		repositoryRefusal.write(w, r, "")
		return nil
	}
	service := receipts.FromContext(ctx)
	if err == nil && service == nil {
		err = errors.New("build receipts are not set up")
	}
	if err != nil {
		writeReceiptError(w, r, err)
		return nil
	}
	return &receiptCall{service, repo, receipts.Caller{ID: who.AuthMethod + ":" + who.Subject, Factory: registryCredential(r, who)}}
}

// refuseUnless refuses a call for a decision that was no, or that couldn't be made.
func refuseUnless(w http.ResponseWriter, r *http.Request, err error, no receiptRefusal) {
	if err != nil {
		no = unavailableRefusal
	}
	no.write(w, r, "")
}

// registryCredential returns the token that the caller signed in with. API keys and
// certificates are only for Combine: nothing about those callers can be shown to a
// Factory.
func registryCredential(r *http.Request, who domain.Caller) domain.RegistryCredential {
	_, token, _ := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	token = strings.TrimSpace(token)
	if who.AuthMethod != domain.AuthMethodOIDC || domain.IsAPIKey(token) {
		return domain.RegistryCredential{}
	}
	return domain.NewRegistryCredential(token)
}

func receiptToProto(b *domain.BuildReceipt) *combinev1.BuildReceipt {
	return &combinev1.BuildReceipt{
		ReceiptId: b.ID, RepoId: strconv.FormatInt(b.RepoID, 10), CommitSha: b.CommitSHA,
		BuildJobId: b.BuildJobID, Attempt: b.Attempt, OutputKey: b.OutputKey,
		WorkflowRef: b.WorkflowRef, WorkflowRevision: b.WorkflowRevision, BuilderIdentity: b.BuilderIdentity,
		FactoryId: b.Target.FactoryID, NamespaceId: b.Target.NamespaceID, ImageRepoId: b.Target.ImageRepoID,
		Digest: b.Digest, MediaType: b.MediaType, VerifiedAt: timestamppb.New(b.VerifiedAt),
	}
}

func mayVerifyBuilds(ctx context.Context, repo string) (bool, error) {
	return decide(ctx, policy.CapBuildReceiptVerify, repo, "")
}

func handleVerifyBuild(w http.ResponseWriter, r *http.Request, c *receiptCall) {
	if may, err := mayVerifyBuilds(r.Context(), c.repo.Name); err != nil || !may {
		refuseUnless(w, r, err, permissionRefusal)
		return
	}
	var req combinev1.VerifyBuildReceiptRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxReceiptBody))
	if err == nil {
		err = wire.Unmarshal(body, &req)
	}
	if err != nil {
		receiptRefusals[receipts.InvalidArgument].write(w, r, "body")
		return
	}
	receipt, created, err := c.receipts.Verify(r.Context(), c.by, c.repo.ID, receipts.Request{
		Key: req.GetIdempotencyKey(), JobID: req.GetBuildJobId(), Attempt: req.GetAttempt(), OutputKey: req.GetOutputKey(),
	})
	if err != nil {
		writeReceiptError(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeWire(w, r, status, receiptToProto(receipt))
}

func handleGetBuildReceipt(w http.ResponseWriter, r *http.Request, c *receiptCall) {
	receipt, err := c.receipts.Get(r.Context(), c.by, c.repo.ID, mux.Vars(r)["receipt_id"])
	if err != nil {
		writeReceiptError(w, r, err)
		return
	}
	writeWire(w, r, http.StatusOK, receiptToProto(receipt))
}

// receiptPage reads page_size and page_token. It answers the call itself and returns
// false if the size isn't a number.
func receiptPage(w http.ResponseWriter, r *http.Request) (receipts.Page, bool) {
	q := r.URL.Query()
	page := receipts.Page{Token: q.Get("page_token")}
	if s := q.Get("page_size"); s != "" {
		n, err := strconv.ParseInt(s, 10, 32)
		if err != nil {
			receiptRefusals[receipts.InvalidArgument].write(w, r, "page_size")
			return page, false
		}
		page.Size = int(n)
	}
	return page, true
}

func handleListBuildReceipts(w http.ResponseWriter, r *http.Request, c *receiptCall) {
	page, ok := receiptPage(w, r)
	if !ok {
		return
	}
	found, next, err := c.receipts.List(r.Context(), c.by, c.repo.ID, r.URL.Query().Get("commit_sha"), page)
	if err != nil {
		writeReceiptError(w, r, err)
		return
	}
	out := &combinev1.ListBuildReceiptsResponse{NextPageToken: next}
	for _, b := range found {
		out.Receipts = append(out.Receipts, receiptToProto(b))
	}
	writeWire(w, r, http.StatusOK, out)
}

// handleListImageRepositories answers with the image repositories that builds of the
// repository publish to, of all Factories. So factory_id is only in the entries.
func handleListImageRepositories(w http.ResponseWriter, r *http.Request, c *receiptCall) {
	found, err := c.receipts.ImageRepositories(r.Context(), c.by, c.repo.ID)
	if err != nil {
		writeReceiptError(w, r, err)
		return
	}
	out := &factoryv1.ListImageRepositoriesResponse{}
	for _, i := range found {
		out.Repositories = append(out.Repositories, &factoryv1.ImageRepository{
			FactoryId: i.Target.FactoryID, ImageRepoId: i.Target.ImageRepoID, NamespaceId: i.Target.NamespaceID,
			Name: i.Name, FullName: i.FullName, CreatedAt: optionalTime(i.CreatedAt),
		})
	}
	writeWire(w, r, http.StatusOK, out)
}

func handleListRepoImages(w http.ResponseWriter, r *http.Request, c *receiptCall) {
	page, ok := receiptPage(w, r)
	if !ok {
		return
	}
	vars := mux.Vars(r)
	found, err := c.receipts.Images(r.Context(), c.by, c.repo.ID, vars["factory_id"], vars["image_repo_id"], page)
	if errors.Is(err, receipts.ErrNoImageRepository) {
		receiptRefusal{refusedRepository, http.StatusNotFound, "Image repository not found."}.write(w, r, "")
		return
	}
	if err != nil {
		writeReceiptError(w, r, err)
		return
	}
	out := &factoryv1.ListImagesResponse{FactoryId: vars["factory_id"], RegistryOrigin: found.RegistryOrigin, NextPageToken: found.NextPageToken}
	for _, i := range found.Images {
		out.Images = append(out.Images, imageToProto(i))
	}
	writeWire(w, r, http.StatusOK, out)
}

func optionalTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

func imageToProto(i *domain.ContainerImage) *factoryv1.ImageManifest {
	out := &factoryv1.ImageManifest{
		FactoryId: i.Target.FactoryID, ImageRepoId: i.Target.ImageRepoID, NamespaceId: i.Target.NamespaceID,
		FullName: i.FullName, Digest: i.Digest, MediaType: i.MediaType, SizeBytes: i.SizeBytes,
		PushedAt: optionalTime(i.PushedAt), PushedBy: i.PushedBy, PullRef: i.PullRef,
	}
	for _, t := range i.Tags {
		out.Tags = append(out.Tags, &factoryv1.ImageTag{
			Name: t.Name, PullRef: t.PullRef, Protected: t.Protected, UpdatedAt: optionalTime(t.UpdatedAt), PushedBy: t.PushedBy,
		})
	}
	for _, p := range i.Platforms {
		out.Platforms = append(out.Platforms, &factoryv1.ImagePlatform{
			Digest: p.Digest, Os: p.OS, Architecture: p.Architecture, Variant: p.Variant, SizeBytes: p.SizeBytes, MediaType: p.MediaType,
		})
	}
	if c := i.Claims; c != nil {
		out.ClientMetadata = &factoryv1.UntrustedClientMetadata{
			Annotations: c.Annotations, Labels: c.Labels, ImportSourceRef: c.ImportSourceRef, ImportSourceDigest: c.ImportSourceDigest,
		}
	}
	return out
}
