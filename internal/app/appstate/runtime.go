package appstate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Error codes of workfort/combine/v1/app_state.proto that writes use.
const (
	codeStaleRevision = "stale_revision"
	codeTooLarge      = "too_large"
	codeInvalidState  = "invalid_state"
	codeHashMismatch  = "hash_mismatch"
	codeMissingFiles  = "missing_files"
	codeKeyReused     = "key_reused"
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

var errStorage = &apiError{http.StatusServiceUnavailable, codeStorageUnavailable, "app state cannot be stored right now"}

var errInvalidKey = invalid("idempotency_key must have 1 to %d printable ASCII characters", maxKeyLength)

func validKey(key string) bool {
	return key != "" && len(key) <= maxKeyLength && !strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' })
}

func tooLarge(format string, args ...any) error {
	return &apiError{http.StatusRequestEntityTooLarge, codeTooLarge, fmt.Sprintf(format, args...)}
}

func invalidState(format string, args ...any) error {
	return &apiError{http.StatusUnprocessableEntity, codeInvalidState, fmt.Sprintf(format, args...)}
}

func hashMismatch(format string, args ...any) error {
	return &apiError{http.StatusUnprocessableEntity, codeHashMismatch, fmt.Sprintf(format, args...)}
}

// checkGrant returns the slot that a grant is for. The slot must be the user's
// and of the build, and the user must still be allowed to use the build. Every
// call checks this again, and never says what did not match.
func (m *Module) checkGrant(ctx context.Context, g *combinev1.AppStateGrant) (*slot, error) {
	if g == nil {
		return nil, invalid("grant is required")
	}
	if h := g.GetHost(); h == "" || len(h) > 253 || !plainText(h) || strings.ContainsAny(h, "/:@?# ") {
		return nil, invalid("grant.host must be a host name without scheme or port")
	}
	if g.GetUserId() == "" || !plainText(g.GetUserId()) || !plainText(g.GetSlotId()) {
		return nil, errNotFound
	}
	s, err := m.store.slot(ctx, m.store.db, g.GetUserId(), g.GetSlotId())
	if err != nil {
		return nil, err
	}
	b := g.GetBuild()
	if s.projectID != b.GetProjectId() || s.appID != b.GetAppId() || s.digest != b.GetBundleDigest() {
		return nil, errNotFound
	}
	if err := m.mayUse(ctx, s.userID, s.projectID, s.appID, s.digest); err != nil {
		return nil, err
	}
	return s, nil
}

// load returns nil while the slot is empty.
func (m *Module) load(ctx context.Context, s *slot) (*combinev1.AppStateSnapshot, error) {
	if s.revision == 0 {
		return nil, nil
	}
	snap, err := m.store.currentSnapshot(ctx, s.id)
	if err != nil {
		return nil, err
	}
	return snap.proto(), nil
}

// openFile opens a file of one of the slot's snapshots.
func (m *Module) openFile(ctx context.Context, s *slot, snapshotID, sha string) (*os.File, int64, error) {
	if !plainText(snapshotID) || !isSHA256(sha) {
		return nil, 0, errNotFound
	}
	size, err := m.store.fileSize(ctx, s.id, snapshotID, sha)
	if err != nil {
		return nil, 0, err
	}
	if ok, err := m.storage.has(s.userID, sha, size); err != nil || !ok {
		if m.storage.problem() != "" {
			return nil, 0, errStorage
		}
		return nil, 0, errors.Join(errors.New("a stored file is missing or damaged"), err)
	}
	f, err := os.Open(m.storage.objectPath(s.userID, sha))
	return f, size, err
}

// beginWrite declares a write, resumes it, or returns its result. The slot does
// not change until the write is complete.
func (m *Module) beginWrite(ctx context.Context, s *slot, req *combinev1.BeginAppStateWriteRequest) (*combinev1.BeginAppStateWriteResponse, error) {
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
	if m.storage.problem() != "" {
		return nil, errStorage
	}

	now := m.now()
	next := write{
		id: uuid.NewString(), userID: s.userID, slotID: s.id, key: key,
		fingerprint:      fingerprint(s.id, req.GetExpectedRevision(), files),
		expectedRevision: req.GetExpectedRevision(), state: writeOpen, size: size,
		createdAt: now.UnixMicro(), expiresAt: now.Add(writeTTL).UnixMicro(),
	}
	resp := &combinev1.BeginAppStateWriteResponse{}
	err = m.store.locked(ctx, s.userID, func(tx tx) error {
		current, err := m.store.slot(ctx, tx, s.userID, s.id)
		if err != nil {
			return err // deleted meanwhile
		}
		w, err := m.store.write(ctx, tx, `user_id = ? AND idempotency_key = ?`, s.userID, key)
		if err != nil {
			return err
		}
		if w != nil && w.expiresAt <= now.UnixMicro() {
			if err := tx.deleteWrite(ctx, w.id); err != nil {
				return err
			}
			w = nil
		}
		switch {
		case w == nil:
			w = &next
			if err := m.checkRate(ctx, tx, limits, s.id, now); err != nil {
				return err
			}
			var freed int64
			if current.revision == next.expectedRevision {
				if _, freed, err = m.store.oldSnapshots(ctx, tx, s.id, limits.KeepSnapshots-1, now.UnixMicro()); err != nil {
					return err
				}
			}
			if err := m.checkSpace(ctx, tx, limits, s.userID, size, freed, true, now); err != nil {
				return err
			}
			if err := tx.insertWrite(ctx, next, files); err != nil {
				return err
			}
		case w.fingerprint != next.fingerprint:
			return &apiError{http.StatusConflict, codeKeyReused, "the idempotency key was used for a different write"}
		case w.state != writeOpen:
			resp.Snapshot, err = m.result(ctx, tx, w, files)
			return err
		default:
			if err := tx.extendWrite(ctx, w.id, next.expiresAt); err != nil {
				return err
			}
		}

		contents, err := m.store.contents(ctx, tx, w.id)
		if err != nil {
			return err
		}
		for _, c := range contents {
			if c.present {
				ok, err := m.storage.has(s.userID, c.sha256, c.size)
				if err != nil {
					return err
				}
				if ok {
					continue
				}
				m.logger.Error("a stored app state file is missing or damaged; asking for it again", "sha256", c.sha256)
				if err := tx.setPresent(ctx, w.id, c.sha256, false); err != nil {
					return err
				}
			}
			resp.MissingSha256 = append(resp.MissingSha256, c.sha256)
		}
		resp.WriteId, resp.ExpiresAt = w.id, timestamppb.New(time.UnixMicro(next.expiresAt))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// result is the answer to every retry of a finished write, also after its
// snapshot was removed. files are those of the write, if the retry has them.
func (m *Module) result(ctx context.Context, q rowQuerier, w *write, files []file) (*combinev1.AppStateSnapshot, error) {
	if w.state == writeStale {
		return nil, staleError(w.snapshotID, w.resultRevision)
	}
	snap, err := m.store.snapshot(ctx, q, `s.id = ?`, w.snapshotID)
	if errors.Is(err, errNotFound) {
		snap, err = &snapshot{
			id: w.snapshotID, slotID: w.slotID, revision: w.resultRevision,
			baseRevision: w.expectedRevision, createdAt: w.finishedAt, files: files,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return snap.proto(), nil
}

// storeFile keeps one file of a write if it has the declared size and SHA-256.
// length is that of body, or -1 if unknown.
func (m *Module) storeFile(ctx context.Context, s *slot, writeID, sha string, length int64, body io.Reader) (*combinev1.UploadAppStateFileResponse, error) {
	if !plainText(writeID) || !isSHA256(sha) {
		return nil, errNotFound
	}
	done, err := m.alone(ctx, writeID+"/"+sha)
	if err != nil {
		return nil, err
	}
	defer done()

	if _, err := m.store.slotWrite(ctx, m.store.db, s.id, writeID, m.now().UnixMicro()); err != nil {
		return nil, err
	}
	contents, err := m.store.contents(ctx, m.store.db, writeID)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(contents, func(c content) bool { return c.sha256 == sha })
	if i < 0 {
		return nil, errNotFound
	}
	c := contents[i]
	if length >= 0 && length != c.size {
		return nil, hashMismatch("the body has %d bytes, not the declared %d", length, c.size)
	}
	if m.storage.problem() != "" {
		return nil, errStorage
	}
	// The file is received in full even if the user has it in another slot, so
	// that the answer does not tell.
	temp, err := m.storage.receive(sha, c.size, body)
	if err != nil {
		return nil, err
	}
	defer os.Remove(temp) //nolint: errcheck // gone once it is moved

	// The file is complete, so keep it even if the client has gone away.
	ctx = context.WithoutCancel(ctx)
	err = m.store.locked(ctx, s.userID, func(tx tx) error {
		now := m.now()
		w, err := m.store.slotWrite(ctx, tx, s.id, writeID, now.UnixMicro())
		if err != nil {
			return err
		}
		if w.state != writeOpen {
			return errNotFound
		}
		if err := tx.setPresent(ctx, writeID, sha, true); err != nil {
			return err
		}
		if err := tx.extendWrite(ctx, writeID, now.Add(writeTTL).UnixMicro()); err != nil {
			return err
		}
		return m.storage.keep(temp, s.userID, sha)
	})
	if err != nil {
		return nil, err
	}
	return &combinev1.UploadAppStateFileResponse{Sha256: sha, Size: c.size}, nil
}

// completeWrite makes a write the slot's current snapshot in one step, and
// removes old snapshots. If the slot moved on since the write's revision, it
// keeps the write as a conflict instead, and leaves everything else as it is.
func (m *Module) completeWrite(ctx context.Context, s *slot, writeID string) (*combinev1.AppStateSnapshot, error) {
	if !plainText(writeID) {
		return nil, errNotFound
	}
	if m.storage.problem() != "" {
		return nil, errStorage
	}
	limits, err := m.limits(ctx)
	if err != nil {
		return nil, fmt.Errorf("read limits: %w", err)
	}
	var snap *combinev1.AppStateSnapshot
	var conflict error
	removed := false
	err = m.store.locked(ctx, s.userID, func(tx tx) error {
		now := m.now()
		w, err := m.store.slotWrite(ctx, tx, s.id, writeID, now.UnixMicro())
		if err != nil {
			return err
		}
		if w.state != writeOpen {
			snap, err = m.result(ctx, tx, w, nil)
			return err
		}
		contents, err := m.store.contents(ctx, tx, w.id)
		if err != nil {
			return err
		}
		missing := 0
		for _, c := range contents {
			ok := c.present
			if ok {
				if ok, err = m.storage.has(s.userID, c.sha256, c.size); err != nil {
					return err
				}
			}
			if !ok {
				missing++
			}
		}
		if missing > 0 {
			return &apiError{http.StatusConflict, codeMissingFiles, fmt.Sprintf("%d of %d files are not sent yet; begin again to list them", missing, len(contents))}
		}

		current, err := m.store.slot(ctx, tx, s.userID, s.id)
		if err != nil {
			return err
		}
		next := snapshot{id: uuid.NewString(), slotID: s.id, baseRevision: w.expectedRevision, createdAt: now.UnixMicro(), size: w.size}
		stale := current.revision != w.expectedRevision
		var old []string
		var freed int64
		if !stale {
			next.revision = current.revision + 1
			if old, freed, err = m.store.oldSnapshots(ctx, tx, s.id, limits.KeepSnapshots-1, now.UnixMicro()); err != nil {
				return err
			}
		}
		// Again, because a conflict takes more space than was expected at the
		// start, and the limits may have changed. If it does not fit, the write
		// stays open, so that it can still be completed once there is room.
		if err := m.checkSpace(ctx, tx, limits, s.userID, w.size, freed, false, now); err != nil {
			return err
		}
		if err := tx.insertSnapshot(ctx, w.id, next); err != nil {
			return err
		}
		if stale {
			conflict = staleError(next.id, current.revision)
			return tx.finishWrite(ctx, w.id, writeStale, next.id, current.revision, now)
		}
		if err := tx.switchSlot(ctx, next); err != nil {
			return err
		}
		if err := tx.deleteSnapshots(ctx, old); err != nil {
			return err
		}
		removed = len(old) > 0
		stored, err := m.store.snapshot(ctx, tx, `s.id = ?`, next.id)
		if err != nil {
			return err
		}
		snap = stored.proto()
		return tx.finishWrite(ctx, w.id, writeComplete, next.id, next.revision, now)
	})
	if err != nil {
		return nil, err
	}
	if removed {
		m.deleteUnused(ctx, s.userID)
	}
	return snap, conflict
}

func (m *Module) deleteSlot(ctx context.Context, userID, slotID string) error {
	if err := m.store.locked(ctx, userID, func(tx tx) error {
		n, err := tx.exec(ctx, `DELETE FROM app_state_slots WHERE id = ? AND user_id = ?`, slotID, userID)
		if err != nil {
			return fmt.Errorf("delete slot: %w", err)
		}
		if n == 0 {
			return errNotFound
		}
		return tx.withdrawDeleted(ctx, userID, m.now().UnixMicro())
	}); err != nil {
		return err
	}
	m.deleteUnused(ctx, userID)
	return nil
}

// deleteUnused deletes the user's contents that nothing uses any more. What
// fails, sweep repeats.
func (m *Module) deleteUnused(ctx context.Context, userID string) {
	ctx = context.WithoutCancel(ctx)
	for more := true; more; {
		// Without the folder, the files would be forgotten and stay.
		if msg, _ := m.storage.test(); msg != "" {
			m.logger.Warn("cannot delete unused app state now; trying again later", "problem", msg)
			return
		}
		err := m.store.locked(ctx, userID, func(tx tx) error {
			shas, err := tx.unusedObjects(ctx, userID, deleteBatch)
			more = len(shas) == deleteBatch
			if err != nil || len(shas) == 0 {
				return err
			}
			if err := m.storage.remove(userID, shas); err != nil {
				return err
			}
			return tx.deleteObjects(ctx, userID, shas)
		})
		if err != nil {
			m.logger.Error("failed to delete unused app state; trying again later", "err", err)
			return
		}
	}
}

// sweep drops expired writes, and deletes contents that nothing uses.
func (m *Module) sweep(ctx context.Context) error {
	now := m.now().UnixMicro()
	expired, err := m.store.expiredWrites(ctx, now)
	if err != nil {
		return err
	}
	for _, w := range expired {
		if err := m.store.locked(ctx, w.userID, func(tx tx) error {
			// Unless it was extended meanwhile.
			_, err := tx.exec(ctx, `DELETE FROM app_state_writes WHERE id = ? AND expires_at <= ?`, w.id, now)
			return err
		}); err != nil {
			return fmt.Errorf("drop expired write: %w", err)
		}
	}
	users, err := m.store.usersWithUnusedObjects(ctx)
	if err != nil {
		return err
	}
	for _, userID := range users {
		m.deleteUnused(ctx, userID)
	}
	return m.storage.removeStale()
}

// Start cleans up now and then until Close.
func (m *Module) Start() {
	ctx, cancel := context.WithCancel(context.Background())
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
func checkFiles(in []*combinev1.AppStateFile, l Limits) ([]file, int64, error) {
	if len(in) > l.SnapshotFiles {
		return nil, 0, tooLarge("a snapshot can have at most %d files, not %d", l.SnapshotFiles, len(in))
	}
	files := make([]file, 0, len(in))
	sizes := make(map[string]int64)
	var total int64
	for _, f := range in {
		p, sha, size := f.GetPath(), f.GetSha256(), f.GetSize()
		if problem := pathProblem(p); problem != "" {
			return nil, 0, invalidState("the path %q %s", p, problem)
		}
		if !isSHA256(sha) {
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
		files = append(files, file{p, sha, size})
	}
	slices.SortFunc(files, func(a, b file) int { return cmp.Compare(a.path, b.path) })
	for i := 1; i < len(files); i++ {
		if files[i].path == files[i-1].path {
			return nil, 0, invalidState("the path %q is there twice", files[i].path)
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

func fingerprint(slotID string, revision int64, files []file) string {
	h := sha256.New()
	fmt.Fprintf(h, "%q %d\n", slotID, revision)
	for _, f := range files {
		fmt.Fprintf(h, "%q %s %d\n", f.path, f.sha256, f.size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *snapshot) proto() *combinev1.AppStateSnapshot {
	out := &combinev1.AppStateSnapshot{
		Id: s.id, SlotId: s.slotID, Revision: s.revision, BaseRevision: s.baseRevision, Conflict: s.revision == 0,
		CreatedAt: timestamppb.New(time.UnixMicro(s.createdAt)),
	}
	for _, f := range s.files {
		out.Files = append(out.Files, &combinev1.AppStateFile{Path: f.path, Sha256: f.sha256, Size: f.size})
	}
	return out
}
