// Package receipts keeps Combine's records of the builds it started, and gives verified
// receipts for the container images that they published
// (workfort/combine/v1/build_receipt.proto). The caller must have been authorized in
// Combine before. This package checks what they may see in Factory.
package receipts

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Reason says why a call was refused.
type Reason string

// The reasons, as in BuildReceiptErrorCode.
const (
	InvalidArgument          Reason = "invalid_argument"
	BuildNotFound            Reason = "build_not_found"
	ReceiptNotFound          Reason = "receipt_not_found"
	IdempotencyConflict      Reason = "idempotency_conflict"
	OutputConflict           Reason = "output_conflict"
	AttemptMismatch          Reason = "attempt_mismatch"
	BuildNotDone             Reason = "build_not_done"
	EvidenceMissing          Reason = "evidence_missing"
	EvidenceMismatch         Reason = "evidence_mismatch"
	ImageNotFound            Reason = "image_not_found"
	AuthorizationUnavailable Reason = "authorization_unavailable"
	EvidenceUnavailable      Reason = "evidence_unavailable"
)

// Error is a refused call. Any other error is a fault in Combine.
type Error struct {
	Reason Reason
	// Field is the part of the request or of the evidence that the reason is about. It
	// never has a value from the evidence.
	Field string
	// cause is for the log only.
	cause error
}

func (e *Error) Error() string {
	s := string(e.Reason)
	if e.Field != "" {
		s += " (" + e.Field + ")"
	}
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.cause }

func refuse(reason Reason, field string) *Error { return &Error{Reason: reason, Field: field} }

const (
	ociImageSink = "oci-image"
	jobDone      = "done"

	maxKey          = 128
	defaultPageSize = 50
	maxPageSize     = 200
)

var (
	fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	hexSHA256  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Config is what a Service works with.
type Config struct {
	Store     domain.Store
	Jobs      domain.BuildJobs
	Factories domain.ImageRegistries
	// Now and NewID are for tests.
	Now   func() time.Time
	NewID func() string
}

// Service verifies builds and shows their receipts and images.
type Service struct{ cfg Config }

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = func() string { return "rcpt_" + uuid.NewString() }
	}
	return &Service{cfg}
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

// Caller is who asks.
type Caller struct {
	// ID tells callers apart, for idempotency keys and pages.
	ID string
	// Factory is what they show to a Factory. Without it they can read nothing there.
	Factory domain.RegistryCredential
}

// RecordDispatch keeps the record of a build that Combine starts. Whatever starts builds
// calls it with what Combine itself decided, never with values from a caller. It returns
// domain.ErrAlreadyExists if the repository has another record for this job and output;
// that one stays. The same record again is fine.
func (s *Service) RecordDispatch(ctx context.Context, d domain.BuildDispatch) error {
	for _, f := range []struct{ name, value string }{
		{"nexus_authority", d.NexusAuthority},
		{"build_job_id", d.BuildJobID},
		{"output_key", d.OutputKey},
		{"workflow_ref", d.WorkflowRef},
		{"builder_identity", d.BuilderIdentity},
		{"factory_id", d.Target.FactoryID},
		{"namespace_id", d.Target.NamespaceID},
		{"image_repo_id", d.Target.ImageRepoID},
	} {
		if f.value == "" {
			return fmt.Errorf("build record without %s", f.name)
		}
	}
	switch {
	case d.RepoID <= 0:
		return errors.New("build record without repo_id")
	case !fullCommit.MatchString(d.CommitSHA):
		return errors.New("build record: commit_sha is not a full commit ID")
	case !fullCommit.MatchString(d.WorkflowRevision):
		return errors.New("build record: workflow_revision is not a full commit ID")
	case len(d.Attempts) == 0 || slices.Min(d.Attempts) < 1:
		return errors.New("build record: attempts must be 1 or more")
	}
	d.CreatedAt = s.cfg.Now().UTC().Truncate(time.Millisecond)
	ok, err := s.cfg.Store.AddBuildDispatch(ctx, &d)
	if err != nil || ok {
		return err
	}
	first, err := s.cfg.Store.GetBuildDispatch(ctx, d.RepoID, d.BuildJobID, d.OutputKey)
	if err != nil {
		return err
	}
	same := *first
	same.CreatedAt, same.Attempts = d.CreatedAt, d.Attempts
	if !slices.Equal(first.Attempts, d.Attempts) || fmt.Sprintf("%+v", same) != fmt.Sprintf("%+v", d) {
		return fmt.Errorf("build record: %w", domain.ErrAlreadyExists)
	}
	return nil
}

// Request names one output of one attempt of a build.
type Request struct {
	Key       string
	JobID     string
	Attempt   int32
	OutputKey string
}

func (r Request) check() error {
	switch {
	case r.Key == "" || len(r.Key) > maxKey:
		return refuse(InvalidArgument, "idempotency_key")
	case r.JobID == "":
		return refuse(InvalidArgument, "build_job_id")
	case r.Attempt < 1:
		return refuse(InvalidArgument, "attempt")
	case r.OutputKey == "":
		return refuse(InvalidArgument, "output_key")
	}
	return nil
}

// Verify returns the receipt of a build output, and whether this request made it.
func (s *Service) Verify(ctx context.Context, by Caller, repoID int64, req Request) (*domain.BuildReceipt, bool, error) {
	if err := req.check(); err != nil {
		return nil, false, err
	}
	d, err := s.cfg.Store.GetBuildDispatch(ctx, repoID, req.JobID, req.OutputKey)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, false, err
	}
	var targets []domain.ImageTarget
	if d != nil {
		targets = append(targets, d.Target)
	}
	readable, err := s.readable(ctx, by, targets)
	if err != nil {
		return nil, false, err
	}
	if len(readable) == 0 {
		return nil, false, refuse(BuildNotFound, "")
	}

	call := domain.BuildReceiptCall{CallerID: by.ID, RepoID: repoID, Key: req.Key, BuildJobID: req.JobID, Attempt: req.Attempt, OutputKey: req.OutputKey}
	receipt, created, err := replay(ctx, s.cfg.Store, call)
	if receipt != nil || err != nil {
		return receipt, created, err
	}

	digest, mediaType, err := s.evidence(ctx, by, d, req.Attempt)
	if err != nil {
		return nil, false, err
	}
	fresh := &domain.BuildReceipt{
		ID: s.cfg.NewID(), RepoID: repoID, CommitSHA: d.CommitSHA, BuildJobID: d.BuildJobID, Attempt: req.Attempt, OutputKey: d.OutputKey,
		WorkflowRef: d.WorkflowRef, WorkflowRevision: d.WorkflowRevision, BuilderIdentity: d.BuilderIdentity,
		Target: d.Target, Digest: digest, MediaType: mediaType, VerifiedAt: s.cfg.Now().UTC().Truncate(time.Millisecond),
	}
	err = s.cfg.Store.Transaction(ctx, func(tx domain.Store) error {
		var err error
		if created, err = tx.AddBuildReceipt(ctx, fresh); err != nil {
			return err
		}
		if receipt, err = tx.FindBuildReceipt(ctx, repoID, d.BuildJobID, req.Attempt, d.OutputKey); err != nil {
			return err
		}
		if receipt.Digest != digest || receipt.MediaType != mediaType {
			return refuse(OutputConflict, "")
		}
		call.Created, call.ReceiptID = created, receipt.ID
		if ok, err := tx.AddBuildReceiptCall(ctx, call); err != nil || ok {
			return err
		}
		// Another call with this key finished meanwhile.
		receipt, created, err = replay(ctx, tx, call)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	return receipt, created, nil
}

// replay returns the answer to an earlier call with the same key, or nil if there is none.
func replay(ctx context.Context, store domain.Store, call domain.BuildReceiptCall) (*domain.BuildReceipt, bool, error) {
	earlier, err := store.GetBuildReceiptCall(ctx, call.CallerID, call.RepoID, call.Key)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !earlier.SameRequest(call) {
		return nil, false, refuse(IdempotencyConflict, "")
	}
	receipt, err := store.GetBuildReceipt(ctx, call.RepoID, earlier.ReceiptID)
	return receipt, earlier.Created, err
}

// readable returns the targets that the caller may read in their Factory now.
func (s *Service) readable(ctx context.Context, by Caller, targets []domain.ImageTarget) ([]domain.ImageTarget, error) {
	out, err := s.cfg.Factories.Readable(ctx, by.Factory, targets)
	if err != nil {
		return nil, &Error{Reason: AuthorizationUnavailable, cause: err}
	}
	return out, nil
}

// evidence compares what Nexus and Factory say with Combine's record, and returns the
// digest and media type of the image.
func (s *Service) evidence(ctx context.Context, by Caller, d *domain.BuildDispatch, attempt int32) (digest, mediaType string, err error) {
	if !slices.Contains(d.Attempts, attempt) {
		return "", "", refuse(AttemptMismatch, "")
	}
	if d.NexusAuthority == "" {
		return "", "", refuse(EvidenceMissing, "nexus_authority")
	}
	job, err := s.cfg.Jobs.BuildJob(ctx, d.NexusAuthority, d.BuildJobID)
	switch {
	case errors.Is(err, domain.ErrNexusNotConfigured):
		return "", "", refuse(EvidenceMissing, "nexus_authority")
	case errors.Is(err, domain.ErrNexusIdentity):
		return "", "", refuse(EvidenceMismatch, "nexus_authority")
	case errors.Is(err, domain.ErrNotFound):
		return "", "", refuse(EvidenceMissing, "job")
	case err != nil:
		return "", "", &Error{Reason: EvidenceUnavailable, cause: err}
	}
	image, err := publishedImage(job, d, attempt)
	if err != nil {
		return "", "", err
	}

	stored, err := s.cfg.Factories.Image(ctx, by.Factory, d.Target, image.ManifestDigest)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return "", "", refuse(ImageNotFound, "")
	case err != nil:
		return "", "", &Error{Reason: EvidenceUnavailable, cause: err}
	}
	for _, f := range []struct{ name, got, want string }{
		{"factory_id", stored.Target.FactoryID, d.Target.FactoryID},
		{"namespace_id", stored.Target.NamespaceID, d.Target.NamespaceID},
		{"image_repo_id", stored.Target.ImageRepoID, d.Target.ImageRepoID},
		{"digest", stored.Digest, image.ManifestDigest},
		{"media_type", stored.MediaType, image.MediaType},
	} {
		if f.got != f.want {
			return "", "", refuse(EvidenceMismatch, f.name)
		}
	}
	return image.ManifestDigest, image.MediaType, nil
}

// publishedImage checks the job against Combine's record of it.
func publishedImage(job *domain.BuildJob, d *domain.BuildDispatch, attempt int32) (*domain.BuildSinkImage, error) {
	switch {
	case job.ID != d.BuildJobID:
		return nil, refuse(EvidenceMismatch, "job.id")
	case job.Attempt != attempt:
		return nil, refuse(AttemptMismatch, "")
	case job.State != jobDone:
		return nil, refuse(BuildNotDone, "")
	case job.ResolvedSourceCommit == "":
		return nil, refuse(EvidenceMissing, "resolved_source_commit")
	case job.ResolvedSourceCommit != d.CommitSHA:
		return nil, refuse(EvidenceMismatch, "resolved_source_commit")
	case job.Sink == nil:
		return nil, refuse(EvidenceMissing, "sink_receipt")
	case job.Sink.Type != ociImageSink:
		return nil, refuse(EvidenceMismatch, "sink_receipt.type")
	case job.Sink.Image == nil:
		return nil, refuse(EvidenceMissing, "sink_receipt.oci_image")
	case !hexSHA256.MatchString(job.Sink.Digest):
		return nil, refuse(EvidenceMismatch, "sink_receipt.digest")
	}
	image := job.Sink.Image
	for _, f := range []struct{ name, got, want string }{
		{"registry_id", image.Target.FactoryID, d.Target.FactoryID},
		{"namespace_id", image.Target.NamespaceID, d.Target.NamespaceID},
		{"image_repo_id", image.Target.ImageRepoID, d.Target.ImageRepoID},
		{"output_key", image.OutputKey, d.OutputKey},
		{"media_type", image.MediaType, image.MediaType}, // only has to be there
		{"manifest_digest", image.ManifestDigest, "sha256:" + job.Sink.Digest},
	} {
		if f.got == "" {
			return nil, refuse(EvidenceMissing, "sink_receipt.oci_image."+f.name)
		}
		if f.got != f.want {
			return nil, refuse(EvidenceMismatch, "sink_receipt.oci_image."+f.name)
		}
	}
	return image, nil
}

// Get returns one receipt.
func (s *Service) Get(ctx context.Context, by Caller, repoID int64, id string) (*domain.BuildReceipt, error) {
	r, err := s.cfg.Store.GetBuildReceipt(ctx, repoID, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, err
	}
	var targets []domain.ImageTarget
	if r != nil {
		targets = append(targets, r.Target)
	}
	readable, err := s.readable(ctx, by, targets)
	if err != nil {
		return nil, err
	}
	if len(readable) == 0 {
		return nil, refuse(ReceiptNotFound, "")
	}
	return r, nil
}

// Page is which part of a list to return. Size 0 means the default.
type Page struct {
	Size  int
	Token string
}

func (p Page) limit() (int, error) {
	switch {
	case p.Size < 0:
		return 0, refuse(InvalidArgument, "page_size")
	case p.Size == 0:
		return defaultPageSize, nil
	}
	return min(p.Size, maxPageSize), nil
}

// List returns the receipts of a repository that the caller may see, of one commit if
// commitSHA isn't empty, and the token of the next page.
func (s *Service) List(ctx context.Context, by Caller, repoID int64, commitSHA string, page Page) ([]*domain.BuildReceipt, string, error) {
	if commitSHA != "" && !fullCommit.MatchString(commitSHA) {
		return nil, "", refuse(InvalidArgument, "commit_sha")
	}
	limit, err := page.limit()
	if err != nil {
		return nil, "", err
	}
	list := listID(by, repoID, commitSHA)
	q := domain.BuildReceiptQuery{RepoID: repoID, CommitSHA: commitSHA, Limit: limit + 1} // one more, to see if there are more
	if page.Token != "" {
		if q.After = position(page.Token, list); q.After == nil {
			return nil, "", refuse(InvalidArgument, "page_token")
		}
	}
	targets, err := s.cfg.Store.ListImageTargets(ctx, repoID)
	if err != nil {
		return nil, "", err
	}
	if q.Targets, err = s.readable(ctx, by, targets); err != nil {
		return nil, "", err
	}
	found, err := s.cfg.Store.ListBuildReceipts(ctx, q)
	if err != nil || len(found) <= limit {
		return found, "", err
	}
	found = found[:limit]
	last := found[limit-1]
	next, err := json.Marshal(pageToken{list, last.VerifiedAt.UnixMilli(), last.ID})
	return found, base64.RawURLEncoding.EncodeToString(next), err
}

// pageToken says where a page starts. It gives no access.
type pageToken struct {
	List string `json:"l"`
	At   int64  `json:"t"`
	ID   string `json:"i"`
}

// listID names the list that a token belongs to.
func listID(by Caller, repoID int64, commitSHA string) string {
	b, _ := json.Marshal([]any{by.ID, repoID, commitSHA}) // can't fail
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// position returns nil for a token of another list.
func position(token, list string) *domain.BuildReceiptPosition {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil
	}
	var t pageToken
	if json.Unmarshal(b, &t) != nil || t.List != list || t.ID == "" {
		return nil
	}
	return &domain.BuildReceiptPosition{VerifiedAt: time.UnixMilli(t.At).UTC(), ID: t.ID}
}
