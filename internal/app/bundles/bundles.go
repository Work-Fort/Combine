// Package bundles stores private web bundles: immutable static web builds that
// trusted build jobs upload file by file, and which of them is live on a channel.
// Uploading never changes what is live, and nothing here syncs to an upstream.
package bundles

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"charm.land/log/v2"
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Combine/internal/app/settings"
	"github.com/Work-Fort/Combine/internal/domain"
)

const (
	// UploadTTL is how long an upload may go without a new file before it is
	// dropped and its reserved space released.
	UploadTTL = time.Hour
	// SweepInterval is how often abandoned uploads are looked for.
	SweepInterval = 5 * time.Minute
)

// Codes of refused requests. Those in web_bundle.proto keep its meaning.
const (
	CodeInvalidRequest = "invalid_request"
	CodeInvalidBundle  = "invalid_bundle"
	CodeInvalidCover   = "invalid_cover"
	CodeTooLarge       = "too_large"
	CodeOverBudget     = "over_budget"
	CodeHashMismatch   = "hash_mismatch"
	CodeMissingFiles   = "missing_files"
	CodeJobConflict    = "job_conflict"
	CodeUploadNotFound = "upload_not_found"
	CodeUnknownFile    = "unknown_file"
	CodeNoReceipt      = "no_receipt"
	CodeStaleRevision  = "stale_revision"
	CodeTestChannel    = "test_channel"
	CodeNotPromoted    = "not_promoted"
	CodeNotFound       = "not_found"
)

// Error is a refused request.
type Error struct {
	Code, Message string
	// Receipt is that of the completed upload, with CodeJobConflict.
	Receipt *combinev1.WebBundleReceipt
	// Current is the live build with CodeStaleRevision, or nil if there is none.
	Current *combinev1.WebBundlePromotion
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func refuse(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

var errNoUpload = &Error{Code: CodeUploadNotFound, Message: "no such upload; it may have expired or been replaced, so begin again"}

// Service stores bundles below one folder and records them in the database.
type Service struct {
	store    domain.Store
	settings *settings.Service
	dir      string
	logger   *log.Logger
	now      func() time.Time

	mu sync.Mutex
	// receiving holds the files being received, closed when done. Only one
	// request at a time writes a file of an upload, so what is on disk never
	// exceeds what the upload reserved.
	receiving map[string]chan struct{}

	// promoted has an element while a promotion is not in the promoted folder.
	promoted chan struct{}
}

// New returns a Service that keeps its files in dir, and those of promoted builds
// in PromotedDir next to it too.
func New(store domain.Store, settings *settings.Service, dir string, logger *log.Logger) *Service {
	return &Service{
		store: store, settings: settings, dir: dir, logger: logger, now: time.Now,
		receiving: make(map[string]chan struct{}), promoted: make(chan struct{}, 1),
	}
}

func (s *Service) objectPath(projectID, sha string) string {
	return filepath.Join(s.dir, "objects", projectID, sha[:2], sha)
}

func (s *Service) incompleteDir() string { return filepath.Join(s.dir, "incomplete") }

// onDisk reports whether a stored content is really there.
func (s *Service) onDisk(projectID string, c domain.WebBundleContent) (bool, error) {
	info, err := os.Stat(s.objectPath(projectID, c.SHA256))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Size() == c.Size, nil
}

// locked runs fn in a transaction that no other change of bundles overlaps.
func (s *Service) locked(ctx context.Context, fn func(tx domain.Store) error) error {
	return s.store.Transaction(ctx, func(tx domain.Store) error {
		if err := tx.LockWebBundles(ctx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// Begin declares a bundle and reserves space for the files that its project
// does not store yet. CheckTarget must have accepted req, and caller must be
// allowed to upload for the owner that req names. Only caller may continue the
// upload; while it is in progress, nobody else may begin one for the same job.
func (s *Service) Begin(ctx context.Context, caller string, req *combinev1.BeginWebBundleUploadRequest) (*combinev1.BeginWebBundleUploadResponse, error) {
	contents, err := checkManifest(req.GetManifest())
	if err != nil {
		return nil, err
	}
	manifest, err := wire.Marshal(req.GetManifest())
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	// Abandoned uploads must not count against this one.
	if err := s.Sweep(ctx); err != nil {
		return nil, err
	}
	budget, err := s.Budget(ctx)
	if err != nil {
		return nil, err
	}

	now := s.now()
	job := domain.WebBundleJob{ProjectID: req.GetProjectId(), AppID: appID(req), JobID: req.GetJobId()}
	next := &domain.WebBundleUpload{
		ID: "upl_" + rand.Text(), WebBundleJob: job,
		WebBundleUploader: domain.WebBundleUploader{
			Caller: caller,
			Owner:  domain.Principal{Kind: req.GetOwner().GetKind(), ID: req.GetOwner().GetId()},
		},
		SourceSHA: req.GetSourceSha(), Digest: Digest(req.GetManifest()),
		Manifest: string(manifest), CreatedAt: now, ExpiresAt: now.Add(UploadTTL), Files: contents,
	}
	resp := &combinev1.BeginWebBundleUploadResponse{}
	var replaced *domain.WebBundleUpload
	err = s.locked(ctx, func(tx domain.Store) error {
		receipt, err := tx.GetWebBundleReceipt(ctx, job)
		if err == nil {
			if receipt.Digest != next.Digest || receipt.SourceSHA != next.SourceSHA {
				return &Error{
					Code:    CodeJobConflict,
					Message: fmt.Sprintf("job %s already uploaded a different bundle or source SHA for this app", job.JobID),
					Receipt: toProto(receipt),
				}
			}
			resp.Receipt = toProto(receipt)
			return nil
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return err
		}

		id, reserves := next.ID, true
		current, err := tx.GetWebBundleUploadByJob(ctx, job)
		switch {
		case err == nil && current.Digest == next.Digest && current.SourceSHA == next.SourceSHA && current.WebBundleUploader == next.WebBundleUploader:
			// Its space is reserved already.
			id, reserves = current.ID, false
			if err := tx.ExtendWebBundleUpload(ctx, id, next.ExpiresAt); err != nil {
				return err
			}
		case err == nil && current.Caller != "" && current.WebBundleUploader != next.WebBundleUploader:
			// The session is bound: another caller, or the same caller for another
			// owner, must not take over or end it.
			return refuse(CodeJobConflict, "job %s has an upload in progress by another caller or for another owner", job.JobID)
		case err == nil:
			// New content from the same uploader, or a session from before
			// uploads were bound to their caller.
			replaced = current
			if err := tx.DeleteWebBundleUpload(ctx, current.ID); err != nil {
				return err
			}
		case !errors.Is(err, domain.ErrNotFound):
			return err
		}
		if id == next.ID {
			if err := tx.CreateWebBundleUpload(ctx, next); err != nil {
				return err
			}
		}
		if replaced != nil {
			if err := deleteUnused(ctx, tx, replaced); err != nil {
				return err
			}
		}

		upload, err := tx.GetWebBundleUpload(ctx, id)
		if err != nil {
			return err
		}
		var needed int64
		for _, c := range upload.Files {
			if c.Stored {
				ok, err := s.onDisk(job.ProjectID, c)
				if err != nil {
					return err
				}
				if ok {
					continue
				}
				// Lost or damaged on disk: have it sent again.
				s.logger.Error("a stored web bundle file is missing or damaged", "project", job.ProjectID, "sha256", c.SHA256)
				if err := tx.DeleteWebBundleObject(ctx, job.ProjectID, c.SHA256); err != nil {
					return err
				}
			}
			needed += c.Size
			resp.MissingSha256 = append(resp.MissingSha256, c.SHA256)
		}
		if reserves && needed > 0 {
			usage, err := tx.WebBundleUsage(ctx)
			if err != nil {
				return err
			}
			if usage > budget {
				return refuse(CodeOverBudget, "this upload needs %s, but %s of the %s for web bundles are stored or reserved",
					size(needed), size(usage-needed), size(budget))
			}
		}
		resp.UploadId, resp.ExpiresAt = id, timestamppb.New(next.ExpiresAt)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replaced != nil {
		s.logger.Info("replaced an unfinished web bundle upload", "project", job.ProjectID, "app", job.AppID, "job", job.JobID)
		s.removeUnrecorded(ctx, replaced.ProjectID, replaced.Files)
	}
	return resp, nil
}

// Target returns the job that an upload or its receipt belongs to, and who
// uploads it.
func (s *Service) Target(ctx context.Context, uploadID string) (domain.WebBundleJob, domain.WebBundleUploader, error) {
	receipt, err := s.store.GetWebBundleReceiptByUpload(ctx, uploadID)
	if err == nil {
		return receipt.WebBundleJob, receipt.WebBundleUploader, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return domain.WebBundleJob{}, domain.WebBundleUploader{}, err
	}
	upload, err := s.upload(ctx, s.store, uploadID)
	if err != nil {
		return domain.WebBundleJob{}, domain.WebBundleUploader{}, err
	}
	return upload.WebBundleJob, upload.WebBundleUploader, nil
}

// upload returns an upload that has not expired.
func (s *Service) upload(ctx context.Context, store domain.Store, id string) (*domain.WebBundleUpload, error) {
	u, err := store.GetWebBundleUpload(ctx, id)
	if errors.Is(err, domain.ErrNotFound) || err == nil && !u.ExpiresAt.After(s.now()) {
		return nil, errNoUpload
	}
	return u, err
}

func findContent(u *domain.WebBundleUpload, sha string) (domain.WebBundleContent, error) {
	for _, c := range u.Files {
		if c.SHA256 == sha {
			return c, nil
		}
	}
	return domain.WebBundleContent{}, refuse(CodeUnknownFile, "the upload has no file with this SHA-256")
}

// StoreFile streams one file of an upload to disk and keeps it if it has the
// declared size and SHA-256. length is that of body, or -1 if unknown.
func (s *Service) StoreFile(ctx context.Context, uploadID, sha string, length int64, body io.Reader) (*combinev1.UploadWebBundleFileResponse, error) {
	done, err := s.receive(ctx, uploadID+"/"+sha)
	if err != nil {
		return nil, err
	}
	defer done()

	upload, err := s.upload(ctx, s.store, uploadID)
	if err != nil {
		if receipt, rerr := s.store.GetWebBundleReceiptByUpload(ctx, uploadID); rerr == nil {
			return nil, refuse(CodeUploadNotFound, "the upload of job %s is already complete", receipt.JobID)
		}
		return nil, err
	}
	content, err := findContent(upload, sha)
	if err != nil {
		return nil, err
	}
	if length >= 0 && length != content.Size {
		return nil, refuse(CodeHashMismatch, "the body has %d bytes, not the declared %d", length, content.Size)
	}
	resp := &combinev1.UploadWebBundleFileResponse{Sha256: sha, Size: content.Size}
	if content.Stored {
		ok, err := s.onDisk(upload.ProjectID, content)
		if err != nil {
			return nil, err
		}
		if ok {
			// Read the body, or clients may see a broken connection instead of
			// the answer.
			_, _ = io.Copy(io.Discard, io.LimitReader(body, content.Size))
			return resp, nil
		}
	}
	if err := s.store.ExtendWebBundleUpload(ctx, uploadID, s.now().Add(UploadTTL)); err != nil {
		return nil, err
	}

	temp, err := s.writeTemp(content, body)
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp) //nolint: errcheck // gone once it is moved

	// The file is complete, so keep it even if the client has gone away.
	ctx = context.WithoutCancel(ctx)
	err = s.locked(ctx, func(tx domain.Store) error {
		if _, err := s.upload(ctx, tx, uploadID); err != nil {
			return err
		}
		if err := tx.CreateWebBundleObject(ctx, upload.ProjectID, sha, content.Size, s.now()); err != nil {
			return err
		}
		if err := tx.ExtendWebBundleUpload(ctx, uploadID, s.now().Add(UploadTTL)); err != nil {
			return err
		}
		object := s.objectPath(upload.ProjectID, sha)
		if err := os.MkdirAll(filepath.Dir(object), 0o750); err != nil {
			return err
		}
		if err := os.Rename(temp, object); err != nil {
			return err
		}
		return syncDir(filepath.Dir(object))
	})
	if err != nil {
		s.removeUnrecorded(ctx, upload.ProjectID, []domain.WebBundleContent{content})
		return nil, err
	}
	return resp, nil
}

// receive waits until no other request receives the file key.
func (s *Service) receive(ctx context.Context, key string) (done func(), err error) {
	for {
		s.mu.Lock()
		busy, ok := s.receiving[key]
		if !ok {
			mine := make(chan struct{})
			s.receiving[key] = mine
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				delete(s.receiving, key)
				close(mine)
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// writeTemp streams body to a new file and verifies it.
func (s *Service) writeTemp(c domain.WebBundleContent, body io.Reader) (_ string, err error) {
	if err := os.MkdirAll(s.incompleteDir(), 0o750); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.incompleteDir(), c.SHA256[:12]+"-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()

	// One byte more than declared is enough to see that there is too much.
	source := &sourceReader{r: io.LimitReader(body, c.Size+1)}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), source)
	if source.err != nil {
		return "", refuse(CodeHashMismatch, "the body was cut off after %d of %d bytes", n, c.Size)
	}
	if err != nil {
		return "", err
	}
	if n != c.Size {
		return "", refuse(CodeHashMismatch, "the body does not have the declared %d bytes", c.Size)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != c.SHA256 {
		return "", refuse(CodeHashMismatch, "the body has the SHA-256 %s", got)
	}
	return f.Name(), f.Sync()
}

// sourceReader keeps the error of reading r, to tell a client that broke off
// from a full disk.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Complete turns an upload whose files are all stored into a bundle and returns
// its receipt. Repeating it returns the same receipt.
func (s *Service) Complete(ctx context.Context, uploadID string) (*combinev1.WebBundleReceipt, error) {
	var receipt *domain.WebBundleReceipt
	err := s.locked(ctx, func(tx domain.Store) error {
		var err error
		receipt, err = tx.GetWebBundleReceiptByUpload(ctx, uploadID)
		if !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		upload, err := s.upload(ctx, tx, uploadID)
		if err != nil {
			return err
		}
		missing := 0
		for _, c := range upload.Files {
			ok := c.Stored
			if ok {
				if ok, err = s.onDisk(upload.ProjectID, c); err != nil {
					return err
				}
			}
			if !ok {
				missing++
			}
		}
		if missing > 0 {
			return refuse(CodeMissingFiles, "%d of %d files are not uploaded yet; begin again to list them", missing, len(upload.Files))
		}
		var manifest combinev1.WebBundleManifest
		if err := wire.Unmarshal([]byte(upload.Manifest), &manifest); err != nil {
			return fmt.Errorf("decode stored manifest: %w", err)
		}
		if err := s.checkCover(upload.ProjectID, &manifest); err != nil {
			return err
		}
		// The digest of what is stored, not what Begin noted.
		digest := Digest(&manifest)
		if digest != upload.Digest {
			return fmt.Errorf("stored manifest of upload %s has the digest %s, not %s", uploadID, digest, upload.Digest)
		}

		now := s.now().UTC().Truncate(time.Second)
		if err := tx.CreateWebBundle(ctx, &domain.WebBundle{
			ProjectID: upload.ProjectID, Digest: digest, Manifest: upload.Manifest, CreatedAt: now,
		}, upload.Files); err != nil {
			return err
		}
		receipt = &domain.WebBundleReceipt{
			WebBundleJob: upload.WebBundleJob, WebBundleUploader: upload.WebBundleUploader, UploadID: uploadID, SourceSHA: upload.SourceSHA, Digest: digest, UploadedAt: now,
		}
		if err := tx.CreateWebBundleReceipt(ctx, receipt); err != nil {
			return err
		}
		return tx.DeleteWebBundleUpload(ctx, uploadID)
	})
	if err != nil {
		return nil, err
	}
	return toProto(receipt), nil
}

// checkCover verifies the content of the cover, whatever its name says, and that
// its declared media type is the one of the content. OpenCover would never serve
// any other cover.
func (s *Service) checkCover(projectID string, m *combinev1.WebBundleManifest) error {
	for _, f := range m.GetFiles() {
		if m.GetLaunch().GetCover() == "" || f.GetPath() != m.GetLaunch().GetCover() {
			continue
		}
		file, err := os.Open(s.objectPath(projectID, f.GetSha256()))
		if err != nil {
			return err
		}
		defer file.Close()
		mediaType, err := coverType(file)
		if err != nil {
			return err
		}
		if mediaType == "" {
			return refuse(CodeInvalidCover, "the cover %q is not a PNG, JPEG or WebP image", f.GetPath())
		}
		if f.GetMediaType() != mediaType {
			return refuse(CodeInvalidBundle, "the cover %q is declared as %q, but its content is %q", f.GetPath(), f.GetMediaType(), mediaType)
		}
	}
	return nil
}

func toProto(r *domain.WebBundleReceipt) *combinev1.WebBundleReceipt {
	return &combinev1.WebBundleReceipt{
		ProjectId: r.ProjectID, AppId: r.AppID, GameId: r.AppID, JobId: r.JobID, SourceSha: r.SourceSHA,
		Digest: r.Digest, UploadedAt: timestamppb.New(r.UploadedAt),
	}
}

// deleteUnused forgets the files of a dropped upload that nothing else uses.
func deleteUnused(ctx context.Context, tx domain.Store, u *domain.WebBundleUpload) error {
	for _, c := range u.Files {
		if err := tx.DeleteUnusedWebBundleObject(ctx, u.ProjectID, c.SHA256); err != nil {
			return err
		}
	}
	return nil
}

// removeUnrecorded removes those contents from disk that the database does not
// have. It runs after the change is saved, so a crash leaves a spare file rather
// than a bundle without one.
func (s *Service) removeUnrecorded(ctx context.Context, projectID string, contents []domain.WebBundleContent) {
	ctx = context.WithoutCancel(ctx)
	if err := s.locked(ctx, func(tx domain.Store) error {
		for _, c := range contents {
			has, err := tx.HasWebBundleObject(ctx, projectID, c.SHA256)
			if err != nil {
				return err
			}
			if has {
				continue
			}
			if err := os.Remove(s.objectPath(projectID, c.SHA256)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}); err != nil {
		s.logger.Error("failed to remove files of a dropped web bundle upload", "project", projectID, "err", err)
	}
}

// Sweep drops expired uploads with the files only they use, and leftovers of
// interrupted transfers. It never touches a complete bundle.
func (s *Service) Sweep(ctx context.Context) error {
	ids, err := s.store.ListExpiredWebBundleUploads(ctx, s.now())
	if err != nil {
		return err
	}
	for _, id := range ids {
		var dropped *domain.WebBundleUpload
		if err := s.locked(ctx, func(tx domain.Store) error {
			u, err := tx.GetWebBundleUpload(ctx, id)
			if errors.Is(err, domain.ErrNotFound) || err == nil && u.ExpiresAt.After(s.now()) {
				return nil // completed, dropped or extended meanwhile
			}
			if err != nil {
				return err
			}
			if err := tx.DeleteWebBundleUpload(ctx, id); err != nil {
				return err
			}
			dropped = u
			return deleteUnused(ctx, tx, u)
		}); err != nil {
			return err
		}
		if dropped != nil {
			s.logger.Info("dropped an abandoned web bundle upload", "project", dropped.ProjectID, "app", dropped.AppID, "job", dropped.JobID)
			s.removeUnrecorded(ctx, dropped.ProjectID, dropped.Files)
		}
	}
	return s.removeStaleTemps()
}

func (s *Service) removeStaleTemps() error {
	entries, err := os.ReadDir(s.incompleteDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		// A transfer in progress keeps writing, so its file is never this old.
		info, err := e.Info()
		if err != nil || s.now().Sub(info.ModTime()) < UploadTTL {
			continue
		}
		if err := os.Remove(filepath.Join(s.incompleteDir(), e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Run sweeps and keeps the promoted folder up to date until ctx is done. It
// repairs the folder when it starts. Call it only once.
func (s *Service) Run(ctx context.Context) {
	backedUp := s.updateBackup(ctx)
	sweep := func() {
		if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("failed to drop abandoned web bundle uploads", "err", err)
		}
	}
	sweep()
	ticker := time.NewTicker(SweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.promoted:
			backedUp = s.updateBackup(ctx)
		case <-ticker.C:
			sweep()
			if !backedUp {
				backedUp = s.updateBackup(ctx)
			}
		}
	}
}

// Budget returns the bytes that all bundles together may use.
func (s *Service) Budget(ctx context.Context) (int64, error) {
	v, err := s.settings.Usable(ctx, domain.SettingWebBundleBudget)
	if err != nil {
		return 0, err
	}
	return domain.ParseWebBundleBudget(v)
}

// Usage returns the bytes stored plus those that uploads reserve.
func (s *Service) Usage(ctx context.Context) (int64, error) {
	return s.store.WebBundleUsage(ctx)
}
