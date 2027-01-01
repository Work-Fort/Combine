package appstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	maxPathLength = 1024 // bytes
	maxKeyLength  = 128
)

const (
	// writeTTL is how long a write may go without a new file before it is
	// dropped.
	writeTTL = time.Hour
	// resultTTL is how long a retry of a finished write gets its result.
	resultTTL = 30 * 24 * time.Hour
	// sweepInterval is how often abandoned writes are looked for.
	sweepInterval = 5 * time.Minute
	// deleteBatch limits how long deleting files keeps other changes waiting.
	deleteBatch = 200
)

var errInvalidKey = invalid("idempotency_key must have 1 to %d printable ASCII characters", maxKeyLength)

func validKey(key string) bool {
	return key != "" && len(key) <= maxKeyLength && !strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' })
}

// Load returns the current snapshot of the slot of a grant, or nil while the slot is
// empty.
func (m *Module) Load(ctx context.Context, g *combinev1.AppStateGrant) (*combinev1.AppStateSnapshot, error) {
	s, err := m.checkGrant(ctx, g)
	if err != nil {
		return nil, err
	}
	return m.load(ctx, s)
}

// OpenFile opens a file of a snapshot of the slot of a grant, and returns its size.
func (m *Module) OpenFile(ctx context.Context, g *combinev1.AppStateGrant, snapshotID, sha string) (io.ReadCloser, int64, error) {
	s, err := m.checkGrant(ctx, g)
	if err != nil {
		return nil, 0, err
	}
	return m.openFile(ctx, s, snapshotID, sha)
}

// BeginWrite declares a write to the slot of the request's grant, resumes it, or
// returns its result. origins are the web origins that the gateway passed on.
func (m *Module) BeginWrite(ctx context.Context, origins []string, req *combinev1.BeginAppStateWriteRequest) (*combinev1.BeginAppStateWriteResponse, error) {
	s, err := m.checkWriter(ctx, req.GetGrant(), origins)
	if err != nil {
		return nil, err
	}
	return m.beginWrite(ctx, s, req)
}

// StoreFile keeps one file of a write if it has the declared size and SHA-256.
// length is that of body, or -1 if unknown.
func (m *Module) StoreFile(ctx context.Context, g *combinev1.AppStateGrant, origins []string, writeID, sha string, length int64, body io.Reader) (*combinev1.UploadAppStateFileResponse, error) {
	s, err := m.checkWriter(ctx, g, origins)
	if err != nil {
		return nil, err
	}
	return m.storeFile(ctx, s, writeID, sha, length, body)
}

// CompleteWrite makes a write the current snapshot of the slot of a grant.
func (m *Module) CompleteWrite(ctx context.Context, g *combinev1.AppStateGrant, origins []string, writeID string) (*combinev1.AppStateSnapshot, error) {
	s, err := m.checkWriter(ctx, g, origins)
	if err != nil {
		return nil, err
	}
	return m.completeWrite(ctx, s, writeID)
}

// checkWriter is checkGrant for writes. If the gateway passes on the Origin of
// the app's request, it must be the host of the grant.
func (m *Module) checkWriter(ctx context.Context, g *combinev1.AppStateGrant, origins []string) (*Slot, error) {
	s, err := m.checkGrant(ctx, g)
	if err != nil {
		return nil, err
	}
	for _, origin := range origins {
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || !strings.EqualFold(u.Hostname(), g.GetHost()) {
			return nil, refuse(CodeForbidden, "writes must come from the host of the grant")
		}
	}
	return s, nil
}

// checkGrant returns the slot that a grant is for. The slot must be the user's
// and of the build, and the user must still be allowed to use the build. Every
// call checks this again, and never says what did not match.
func (m *Module) checkGrant(ctx context.Context, g *combinev1.AppStateGrant) (*Slot, error) {
	if g == nil {
		return nil, invalid("grant is required")
	}
	if h := g.GetHost(); h == "" || len(h) > 253 || !plainText(h) || strings.ContainsAny(h, "/:@?# ") {
		return nil, invalid("grant.host must be a host name without scheme or port")
	}
	if g.GetUserId() == "" || !plainText(g.GetUserId()) || !plainText(g.GetSlotId()) {
		return nil, ErrNotFound
	}
	s, err := m.store.Slot(ctx, g.GetUserId(), g.GetSlotId())
	if err != nil {
		return nil, err
	}
	b := g.GetBuild()
	if s.ProjectID != b.GetProjectId() || s.AppID != b.GetAppId() || s.Digest != b.GetBundleDigest() {
		return nil, ErrNotFound
	}
	if err := m.mayUse(ctx, s.UserID, s.ProjectID, s.AppID, s.Digest); err != nil {
		return nil, err
	}
	return s, nil
}

// load returns nil while the slot is empty.
func (m *Module) load(ctx context.Context, s *Slot) (*combinev1.AppStateSnapshot, error) {
	if s.Revision == 0 {
		return nil, nil
	}
	snap, err := m.store.CurrentSnapshot(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	return snap.proto(), nil
}

// openFile opens a file of one of the slot's snapshots.
func (m *Module) openFile(ctx context.Context, s *Slot, snapshotID, sha string) (io.ReadCloser, int64, error) {
	if !plainText(snapshotID) || !IsSHA256(sha) {
		return nil, 0, ErrNotFound
	}
	size, err := m.store.FileSize(ctx, s.ID, snapshotID, sha)
	if err != nil {
		return nil, 0, err
	}
	if ok, err := m.files.Has(ObjectName(s.UserID, sha), size); err != nil || !ok {
		if m.files.Problem() != "" {
			return nil, 0, errStorage
		}
		return nil, 0, errors.Join(errors.New("a stored file is missing or damaged"), err)
	}
	f, err := m.files.Open(ObjectName(s.UserID, sha))
	return f, size, err
}

// beginWrite declares a write, resumes it, or returns its result. The slot does
// not change until the write is complete.
func (m *Module) beginWrite(ctx context.Context, s *Slot, req *combinev1.BeginAppStateWriteRequest) (*combinev1.BeginAppStateWriteResponse, error) {
	if req.ExpectedRevision == nil || req.GetExpectedRevision() < 0 {
		return nil, invalid("expected_revision is required and must not be negative")
	}
	key := req.GetIdempotencyKey()
	if !validKey(key) {
		return nil, errInvalidKey
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	files, size, err := checkFiles(req.GetFiles(), limits)
	if err != nil {
		return nil, err
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}

	now := m.now()
	next := Write{
		ID: uuid.NewString(), UserID: s.UserID, SlotID: s.ID, Key: key,
		Fingerprint:      fingerprint(s.ID, req.GetExpectedRevision(), files),
		ExpectedRevision: req.GetExpectedRevision(), State: WriteOpen, Size: size,
		CreatedAt: now.UnixMicro(), ExpiresAt: now.Add(writeTTL).UnixMicro(),
	}
	resp := &combinev1.BeginAppStateWriteResponse{}
	err = m.store.Locked(ctx, s.UserID, func(tx Tx) error {
		current, err := tx.Slot(ctx, s.UserID, s.ID)
		if err != nil {
			return err // deleted meanwhile
		}
		w, err := tx.WriteByKey(ctx, s.UserID, key)
		if err != nil {
			return err
		}
		if w != nil && w.ExpiresAt <= now.UnixMicro() {
			if err := tx.DeleteWrite(ctx, w.ID); err != nil {
				return err
			}
			w = nil
		}
		switch {
		case w == nil:
			w = &next
			if err := m.checkRate(ctx, tx, limits, s.ID, now); err != nil {
				return err
			}
			var freed int64
			if current.Revision == next.ExpectedRevision {
				if _, freed, err = tx.OldSnapshots(ctx, s.ID, limits.KeepSnapshots-1, now.UnixMicro()); err != nil {
					return err
				}
			}
			if err := m.checkSpace(ctx, tx, limits, s.UserID, size, freed, true, now); err != nil {
				return err
			}
			if err := tx.InsertWrite(ctx, next, files); err != nil {
				return err
			}
		case w.Fingerprint != next.Fingerprint:
			return &Error{Code: CodeKeyReused, Message: "the idempotency key was used for a different write"}
		case w.State != WriteOpen:
			resp.Snapshot, err = m.result(ctx, tx, w, files)
			return err
		default:
			if err := tx.ExtendWrite(ctx, w.ID, next.ExpiresAt); err != nil {
				return err
			}
		}

		contents, err := tx.Contents(ctx, w.ID)
		if err != nil {
			return err
		}
		for _, c := range contents {
			if c.Present {
				ok, err := m.files.Has(ObjectName(s.UserID, c.SHA256), c.Size)
				if err != nil {
					return err
				}
				if ok {
					continue
				}
				m.logger.Error("a stored app state file is missing or damaged; asking for it again", "sha256", c.SHA256)
				if err := tx.SetPresent(ctx, w.ID, c.SHA256, false); err != nil {
					return err
				}
			}
			resp.MissingSha256 = append(resp.MissingSha256, c.SHA256)
		}
		resp.WriteId, resp.ExpiresAt = w.ID, timestamppb.New(time.UnixMicro(next.ExpiresAt))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// result is the answer to every retry of a finished write, also after its
// snapshot was removed. files are those of the write, if the retry has them.
func (m *Module) result(ctx context.Context, q Reader, w *Write, files []File) (*combinev1.AppStateSnapshot, error) {
	if w.State == WriteStale {
		return nil, staleError(w.SnapshotID, w.ResultRevision)
	}
	snap, err := q.SnapshotByID(ctx, w.SnapshotID)
	if errors.Is(err, ErrNotFound) {
		snap, err = &Snapshot{
			ID: w.SnapshotID, SlotID: w.SlotID, Revision: w.ResultRevision,
			BaseRevision: w.ExpectedRevision, CreatedAt: w.FinishedAt, Files: files,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return snap.proto(), nil
}

// storeFile keeps one file of a write if it has the declared size and SHA-256.
// length is that of body, or -1 if unknown.
func (m *Module) storeFile(ctx context.Context, s *Slot, writeID, sha string, length int64, body io.Reader) (*combinev1.UploadAppStateFileResponse, error) {
	if !plainText(writeID) || !IsSHA256(sha) {
		return nil, ErrNotFound
	}
	done, err := m.alone(ctx, writeID+"/"+sha)
	if err != nil {
		return nil, err
	}
	defer done()

	if _, err := m.store.SlotWrite(ctx, s.ID, writeID, m.now().UnixMicro()); err != nil {
		return nil, err
	}
	contents, err := m.store.Contents(ctx, writeID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(contents, func(c Content) bool { return c.SHA256 == sha })
	if i < 0 {
		return nil, ErrNotFound
	}
	c := contents[i]
	if length >= 0 && length != c.Size {
		return nil, hashMismatch("the body has %d bytes, not the declared %d", length, c.Size)
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}
	// The file is received in full even if the user has it in another slot, so
	// that the answer does not tell.
	temp, err := m.files.Receive(sha, checked(sha, c.Size, body))
	if err != nil {
		return nil, err
	}
	defer m.files.Discard(temp) //nolint: errcheck // gone once it is moved

	// The file is complete, so keep it even if the client has gone away.
	ctx = context.WithoutCancel(ctx)
	err = m.store.Locked(ctx, s.UserID, func(tx Tx) error {
		now := m.now()
		w, err := tx.SlotWrite(ctx, s.ID, writeID, now.UnixMicro())
		if err != nil {
			return err
		}
		if w.State != WriteOpen {
			return ErrNotFound
		}
		if err := tx.SetPresent(ctx, writeID, sha, true); err != nil {
			return err
		}
		if err := tx.ExtendWrite(ctx, writeID, now.Add(writeTTL).UnixMicro()); err != nil {
			return err
		}
		return m.files.Keep(temp, ObjectName(s.UserID, sha))
	})
	if err != nil {
		return nil, err
	}
	return &combinev1.UploadAppStateFileResponse{Sha256: sha, Size: c.Size}, nil
}

// completeWrite makes a write the slot's current snapshot in one step, and
// removes old snapshots. If the slot moved on since the write's revision, it
// keeps the write as a conflict instead, and leaves everything else as it is.
func (m *Module) completeWrite(ctx context.Context, s *Slot, writeID string) (*combinev1.AppStateSnapshot, error) {
	if !plainText(writeID) {
		return nil, ErrNotFound
	}
	if m.files.Problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	var snap *combinev1.AppStateSnapshot
	var conflict error
	removed := false
	err = m.store.Locked(ctx, s.UserID, func(tx Tx) error {
		now := m.now()
		w, err := tx.SlotWrite(ctx, s.ID, writeID, now.UnixMicro())
		if err != nil {
			return err
		}
		if w.State != WriteOpen {
			snap, err = m.result(ctx, tx, w, nil)
			return err
		}
		contents, err := tx.Contents(ctx, w.ID)
		if err != nil {
			return err
		}
		missing := 0
		for _, c := range contents {
			ok := c.Present
			if ok {
				if ok, err = m.files.Has(ObjectName(s.UserID, c.SHA256), c.Size); err != nil {
					return err
				}
			}
			if !ok {
				missing++
			}
		}
		if missing > 0 {
			return refuse(CodeMissingFiles, "%d of %d files are not sent yet; begin again to list them", missing, len(contents))
		}

		current, err := tx.Slot(ctx, s.UserID, s.ID)
		if err != nil {
			return err
		}
		next := Snapshot{ID: uuid.NewString(), SlotID: s.ID, BaseRevision: w.ExpectedRevision, CreatedAt: now.UnixMicro(), Size: w.Size}
		stale := current.Revision != w.ExpectedRevision
		var old []string
		var freed int64
		if !stale {
			next.Revision = current.Revision + 1
			if old, freed, err = tx.OldSnapshots(ctx, s.ID, limits.KeepSnapshots-1, now.UnixMicro()); err != nil {
				return err
			}
		}
		// Again, because a conflict takes more space than was expected at the
		// start, and the limits may have changed. If it does not fit, the write
		// stays open, so that it can still be completed once there is room.
		if err := m.checkSpace(ctx, tx, limits, s.UserID, w.Size, freed, false, now); err != nil {
			return err
		}
		if err := tx.InsertSnapshot(ctx, w.ID, next); err != nil {
			return err
		}
		if stale {
			conflict = staleError(next.ID, current.Revision)
			return finishWrite(ctx, tx, w, WriteStale, next.ID, current.Revision, now)
		}
		if err := tx.SwitchSlot(ctx, next); err != nil {
			return err
		}
		if err := tx.DeleteSnapshots(ctx, old); err != nil {
			return err
		}
		removed = len(old) > 0
		stored, err := tx.SnapshotByID(ctx, next.ID)
		if err != nil {
			return err
		}
		snap = stored.proto()
		return finishWrite(ctx, tx, w, WriteComplete, next.ID, next.Revision, now)
	})
	if err != nil {
		return nil, err
	}
	if removed {
		m.deleteUnused(ctx, s.UserID)
	}
	return snap, conflict
}

func finishWrite(ctx context.Context, tx Tx, w *Write, state, snapshotID string, revision int64, now time.Time) error {
	w.State, w.SnapshotID, w.ResultRevision = state, snapshotID, revision
	w.FinishedAt, w.ExpiresAt = now.UnixMicro(), now.Add(resultTTL).UnixMicro()
	return tx.FinishWrite(ctx, *w)
}

// deleteUnused deletes the user's contents that nothing uses any more. What
// fails, sweep repeats.
func (m *Module) deleteUnused(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	for more := true; more; {
		// Without the folder, the files would be forgotten and stay.
		if msg, _ := m.files.Check(); msg != "" {
			m.logger.Warn("cannot delete unused app state now; trying again later", "problem", msg)
			return
		}
		err := m.store.Locked(ctx, userID, func(tx Tx) error {
			shas, err := tx.UnusedObjects(ctx, userID, deleteBatch)
			more = len(shas) == deleteBatch
			if err != nil || len(shas) == 0 {
				return err
			}
			objects := make([]string, len(shas))
			for i, sha := range shas {
				objects[i] = ObjectName(userID, sha)
			}
			if err := m.files.Remove(objects); err != nil {
				return err
			}
			return tx.DeleteObjects(ctx, userID, shas)
		})
		if err != nil {
			m.logger.Error("failed to delete unused app state; trying again later", "err", err)
			return
		}
	}
}

// sweep repeats what failed earlier, drops expired writes, and deletes contents that nothing uses.
func (m *Module) sweep(ctx context.Context) error {
	if err := m.Prepare(ctx); err != nil {
		return err
	}
	if err := m.retryRecords(ctx); err != nil {
		m.logger.Error("failed to catch up with app state deletions; trying again later", "err", err)
	}
	now := m.now().UnixMicro()
	expired, err := m.store.ExpiredWrites(ctx, now)
	if err != nil {
		return err
	}
	for _, w := range expired {
		if err := m.store.Locked(ctx, w.UserID, func(tx Tx) error {
			return tx.DeleteExpiredWrite(ctx, w.ID, now)
		}); err != nil {
			return fmt.Errorf("drop expired write: %w", err)
		}
	}
	users, err := m.store.UsersWithUnusedObjects(ctx)
	if err != nil {
		return err
	}
	for _, userID := range users {
		m.deleteUnused(ctx, userID)
	}
	return m.files.RemoveStale(writeTTL)
}

// Start cleans up now and then until Close.
func (m *Module) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.stop = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(sweepInterval)
		defer ticker.Stop()
		for {
			if err := m.sweep(ctx); err != nil && ctx.Err() == nil {
				m.logger.Error("failed to clean up app state", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// checkFiles applies the path rules of app_state.proto and the limits. It
// returns the files sorted by path, and their total size.
func checkFiles(in []*combinev1.AppStateFile, l Limits) ([]File, int64, error) {
	if len(in) > l.SnapshotFiles {
		return nil, 0, tooLarge("a snapshot can have at most %d files, not %d", l.SnapshotFiles, len(in))
	}
	files := make([]File, 0, len(in))
	sizes := make(map[string]int64)
	var total int64
	for _, f := range in {
		p, sha, size := f.GetPath(), f.GetSha256(), f.GetSize()
		if problem := pathProblem(p); problem != "" {
			return nil, 0, invalidState("the path %q %s", p, problem)
		}
		if !IsSHA256(sha) {
			return nil, 0, invalidState("the sha256 of %q must be 64 lowercase hex characters", p)
		}
		if size < 0 {
			return nil, 0, invalidState("the size of %q is negative", p)
		}
		if known, ok := sizes[sha]; ok && known != size {
			return nil, 0, invalidState("%q has the SHA-256 of a file with another size", p)
		}
		sizes[sha] = size
		// Each size is checked first, so the sum cannot overflow.
		if size > MaxFileBytes || size > l.SnapshotBytes || total+size > l.SnapshotBytes {
			return nil, 0, tooLarge("a snapshot can have at most %d bytes", l.SnapshotBytes)
		}
		total += size
		files = append(files, File{p, sha, size})
	}
	slices.SortFunc(files, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	for i := 1; i < len(files); i++ {
		if files[i].Path == files[i-1].Path {
			return nil, 0, invalidState("the path %q is there twice", files[i].Path)
		}
	}
	return files, total, nil
}

func pathProblem(p string) string {
	switch {
	case p == "" || len(p) > maxPathLength:
		return fmt.Sprintf("must have 1 to %d bytes", maxPathLength)
	case !utf8.ValidString(p) || !norm.NFC.IsNormalString(p):
		return "is not UTF-8 in Unicode NFC"
	case strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }):
		return "has a backslash or control character"
	}
	for segment := range strings.SplitSeq(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return `has an empty, "." or ".." segment`
		}
	}
	return ""
}

func fingerprint(slotID string, revision int64, files []File) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %d\n", slotID, revision)
	for _, f := range files {
		fmt.Fprintf(h, "%q %s %d\n", f.Path, f.SHA256, f.Size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Snapshot) proto() *combinev1.AppStateSnapshot {
	out := &combinev1.AppStateSnapshot{
		Id: s.ID, SlotId: s.SlotID, Revision: s.Revision, BaseRevision: s.BaseRevision, Conflict: s.Revision == 0,
		CreatedAt: timestamppb.New(time.UnixMicro(s.CreatedAt)),
	}
	for _, f := range s.Files {
		out.Files = append(out.Files, &combinev1.AppStateFile{Path: f.Path, Sha256: f.SHA256, Size: f.Size})
	}
	return out
}
