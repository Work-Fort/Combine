package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/git-lfs-transfer/transfer"

	"github.com/Work-Fort/Combine/internal/config"
	"github.com/Work-Fort/Combine/internal/domain"
	"github.com/Work-Fort/Combine/internal/infra/accesslog"
	"github.com/Work-Fort/Combine/internal/infra/auth"
	"github.com/Work-Fort/Combine/internal/infra/lfs"
	"github.com/Work-Fort/Combine/internal/infra/policy"
	"github.com/Work-Fort/Combine/internal/infra/storage"
)

// lfsTransfer implements transfer.Backend.
type lfsTransfer struct {
	ctx     context.Context
	cfg     *config.Config
	store   domain.Store
	logger  *log.Logger
	storage domain.LFSStorage
	repo    *domain.Repo
	// op is the operation the session was opened for. Only upload sessions,
	// whose caller was checked for write access, may change anything.
	op string
}

var _ transfer.Backend = &lfsTransfer{}

// LFSTransfer is a Git LFS transfer service handler.
func LFSTransfer(ctx context.Context, cmd ServiceCommand) error {
	if len(cmd.Args) < 2 {
		return errors.New("missing args")
	}

	op := cmd.Args[1]
	if op != lfs.OperationDownload && op != lfs.OperationUpload {
		return errors.New("invalid operation")
	}

	logger := log.FromContext(ctx).WithPrefix("lfs-transfer")
	handler := transfer.NewPktline(cmd.Stdin, cmd.Stdout, &lfsLogger{logger})
	repo := domain.RepoFromContext(ctx)
	if repo == nil {
		logger.Error("no repository in context")
		return domain.ErrRepoNotFound
	}

	// Advertise capabilities.
	for _, cap := range transfer.Capabilities {
		if err := handler.WritePacketText(cap); err != nil {
			logger.Errorf("error sending capability: %s: %v", cap, err)
			return err
		}
	}

	if err := handler.WriteFlush(); err != nil {
		logger.Error("error sending flush", "err", err)
		return err
	}

	repoID := strconv.FormatInt(repo.ID, 10)
	cfg := config.FromContext(ctx)
	datastore := domain.StoreFromContext(ctx)
	processor := transfer.NewProcessor(handler, &lfsTransfer{
		ctx:     ctx,
		cfg:     cfg,
		store:   datastore,
		logger:  logger,
		storage: storage.NewLocalStorage(filepath.Join(cfg.DataPath, "lfs", repoID)),
		repo:    repo,
		op:      op,
	}, &lfsLogger{logger})

	return processor.ProcessCommands(op)
}

// Batch implements transfer.Backend.
func (t *lfsTransfer) Batch(op string, pointers []transfer.BatchItem, _ transfer.Args) ([]transfer.BatchItem, error) {
	entry := accesslog.FromContext(t.ctx)
	for i := range pointers {
		// The object ID becomes part of a path.
		if !(lfs.Pointer{Oid: pointers[i].Oid}).IsValid() {
			pointers[i].Present = false
			entry.AddObjects(1)
			entry.RefuseObject(pointers[i].Oid, accesslog.Invalid)
			continue
		}

		obj, err := t.store.GetLFSObjectByOid(t.ctx, t.repo.ID, pointers[i].Oid)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return pointers, err
		}

		pointers[i].Present, err = t.storage.Exists(path.Join("objects", pointers[i].RelativePath()))
		if err != nil {
			return pointers, err
		}

		if pointers[i].Present && (obj == nil || obj.ID == 0) {
			_, pointers[i].Present, err = domain.RecordStoredLFSObject(t.ctx, t.store, t.storage, t.repo.ID, pointers[i].Oid)
			if err != nil {
				return pointers, err
			}
		}

		// Uploads ask for missing objects.
		if !pointers[i].Present && op == lfs.OperationDownload {
			entry.AddObjects(1)
			entry.RefuseObject(pointers[i].Oid, accesslog.NotFound)
		}
	}

	return pointers, nil
}

// Download implements transfer.Backend.
func (t *lfsTransfer) Download(oid string, _ transfer.Args) (io.ReadCloser, int64, error) {
	entry := accesslog.FromContext(t.ctx)
	entry.AddObjects(1)
	// The object ID becomes part of a path.
	if !(lfs.Pointer{Oid: oid}).IsValid() {
		entry.RefuseObject(oid, accesslog.Invalid)
		return nil, 0, fs.ErrNotExist
	}

	cfg := config.FromContext(t.ctx)
	repoID := strconv.FormatInt(t.repo.ID, 10)
	strg := storage.NewLocalStorage(filepath.Join(cfg.DataPath, "lfs", repoID))
	pointer := transfer.Pointer{Oid: oid}
	obj, err := strg.Open(path.Join("objects", pointer.RelativePath()))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			entry.RefuseObject(oid, accesslog.NotFound)
		}
		return nil, 0, err
	}
	stat, err := obj.Stat()
	if err != nil {
		return nil, 0, err
	}
	return obj, stat.Size(), nil
}

// Upload implements transfer.Backend.
func (t *lfsTransfer) Upload(oid string, size int64, r io.Reader, _ transfer.Args) error {
	if r == nil {
		return fmt.Errorf("no reader: %w", transfer.ErrMissingData)
	}
	entry := accesslog.FromContext(t.ctx)
	// The protocol allows uploads whatever operation the session was opened for.
	entry.SetOperation(accesslog.TransferUpload)
	entry.AddObjects(1)
	if t.op != lfs.OperationUpload {
		// Read the content, so that the next command can follow.
		_, _ = io.Copy(io.Discard, r)
		entry.RefuseObject(oid, accesslog.Forbidden)
		return fmt.Errorf("%w: uploads need a session opened for upload", transfer.ErrForbidden)
	}
	// Limits to branches don't apply here: an object changes nothing until a commit
	// points to it, and the push of that commit is checked.
	err := domain.StoreLFSObject(t.ctx, t.store, t.storage, t.repo.ID, lfs.Pointer{Oid: oid, Size: size}, r)
	if err == nil {
		return nil
	}
	t.logger.Errorf("error storing object: %v", err)
	// Read what is left of the content, so that the next command can follow.
	_, _ = io.Copy(io.Discard, r)
	// The reader checks the content too, and then fails with ErrCorruptData.
	if errors.Is(err, domain.ErrLFSContentMismatch) || errors.Is(err, transfer.ErrCorruptData) {
		reason := accesslog.Mismatch
		if !(lfs.Pointer{Oid: oid}).IsValid() {
			reason = accesslog.Invalid
		}
		entry.RefuseObject(oid, reason)
	}
	if errors.Is(err, domain.ErrLFSContentMismatch) {
		return fmt.Errorf("%w: %w", transfer.ErrCorruptData, err)
	}
	return err
}

// Verify implements transfer.Backend.
func (t *lfsTransfer) Verify(oid string, size int64, _ transfer.Args) (transfer.Status, error) {
	entry := accesslog.FromContext(t.ctx)
	obj, err := t.store.GetLFSObjectByOid(t.ctx, t.repo.ID, oid)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			reason := accesslog.NotFound
			if !(lfs.Pointer{Oid: oid}).IsValid() {
				reason = accesslog.Invalid
			}
			entry.AddObjects(1)
			entry.RefuseObject(oid, reason)
			return transfer.NewStatus(transfer.StatusNotFound, "object not found"), nil
		}
		t.logger.Errorf("error getting object: %v", err)
		return nil, err
	}

	if obj.Size != size {
		t.logger.Errorf("size mismatch: %d != %d", obj.Size, size)
		entry.AddObjects(1)
		entry.RefuseObject(oid, accesslog.Mismatch)
		return transfer.NewStatus(transfer.StatusConflict, "size mismatch"), nil
	}

	return transfer.SuccessStatus(), nil
}

type lfsLockBackend struct {
	*lfsTransfer
	args     map[string]string
	identity *domain.Identity
}

var _ transfer.LockBackend = (*lfsLockBackend)(nil)

// LockBackend implements transfer.Backend.
func (t *lfsTransfer) LockBackend(args transfer.Args) transfer.LockBackend {
	identity := domain.IdentityFromContext(t.ctx)
	if identity == nil {
		t.logger.Errorf("no identity in context while creating lock backend, repo %s", t.repo.Name)
		return nil
	}

	return &lfsLockBackend{t, args, identity}
}

// LockRefusal returns why the caller may not make or remove a lock for ref of
// repo, or "" if they may. Access to the repository must have been checked: that
// check asks about any branch, and no hook sees the ref of a lock.
func LockRefusal(ctx context.Context, repo, ref string) string {
	pol := policy.ActiveFromContext(ctx)
	if pol == nil {
		return ""
	}
	if authID, ok := auth.IdentityFromContext(ctx); ok && pol.AllowsRef(policy.CallerOf(authID), repo, ref) {
		return ""
	}
	if ref == "" {
		return "a lock without a ref needs repo:write that is not limited to branches"
	}
	return fmt.Sprintf("your repo:write access does not cover locks for %q", ref)
}

// Create implements transfer.LockBackend.
func (l *lfsLockBackend) Create(path, refname string) (transfer.Lock, error) {
	if l.op != lfs.OperationUpload {
		return nil, fmt.Errorf("%w: locks need a session opened for upload", transfer.ErrForbidden)
	}
	if reason := LockRefusal(l.ctx, l.repo.Name, refname); reason != "" {
		return nil, fmt.Errorf("%w: %s", transfer.ErrForbidden, reason)
	}
	var lock LFSLock

	if err := l.store.Transaction(l.ctx, func(tx domain.Store) error {
		if err := tx.CreateLFSLockForIdentity(l.ctx, l.repo.ID, l.identity.ID, path, refname); err != nil {
			return err
		}

		var err error
		lk, err := tx.GetLFSLockForIdentityPath(l.ctx, l.repo.ID, l.identity.ID, path)
		if err != nil {
			return err
		}
		lock.lock = lk

		owner, err := tx.GetIdentityByID(l.ctx, lk.IdentityID)
		if err != nil {
			return err
		}
		lock.owner = owner
		return nil
	}); err != nil {
		if errors.Is(err, domain.ErrAlreadyExists) {
			return nil, transfer.ErrConflict
		}
		l.logger.Errorf("error creating lock: %v", err)
		return nil, err
	}

	lock.backend = l

	return &lock, nil
}

// FromID implements transfer.LockBackend. The lock can be another user's:
// Unlock checks the owner.
func (l *lfsLockBackend) FromID(id string) (transfer.Lock, error) {
	iid, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, err
	}
	return l.find(func(tx domain.Store) (*domain.LFSLock, error) {
		return l.lockInRepo(tx, iid)
	})
}

// FromPath implements transfer.LockBackend. The lock can be another user's.
func (l *lfsLockBackend) FromPath(path string) (transfer.Lock, error) {
	return l.find(func(tx domain.Store) (*domain.LFSLock, error) {
		return tx.GetLFSLockForPath(l.ctx, l.repo.ID, path)
	})
}

// find returns the lock that get finds, with its owner.
func (l *lfsLockBackend) find(get func(tx domain.Store) (*domain.LFSLock, error)) (transfer.Lock, error) {
	lock := &LFSLock{backend: l}
	if err := l.store.Transaction(l.ctx, func(tx domain.Store) error {
		var err error
		if lock.lock, err = get(tx); err != nil {
			return err
		}
		lock.owner, err = tx.GetIdentityByID(l.ctx, lock.lock.IdentityID)
		return err
	}); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, transfer.ErrNotFound
		}
		l.logger.Errorf("error getting lock: %v", err)
		return nil, err
	}
	return lock, nil
}

// lockInRepo returns a lock of this repository. IDs are shared by all
// repositories, and the caller's access was only checked for this one.
func (l *lfsLockBackend) lockInRepo(tx domain.Store, id int64) (*domain.LFSLock, error) {
	lock, err := tx.GetLFSLockByID(l.ctx, id)
	if err != nil {
		return nil, err
	}
	if lock.RepoID != l.repo.ID {
		return nil, domain.ErrNotFound
	}
	return lock, nil
}

// Range implements transfer.LockBackend.
func (l *lfsLockBackend) Range(cursor string, limit int, fn func(transfer.Lock) error) (string, error) {
	var nextCursor string
	var locks []*LFSLock

	page, _ := strconv.Atoi(cursor)
	if page <= 0 {
		page = 1
	}

	if limit <= 0 {
		limit = lfs.DefaultLocksLimit
	} else if limit > 100 {
		limit = 100
	}

	if err := l.store.Transaction(l.ctx, func(tx domain.Store) error {
		l.logger.Debug("getting locks", "limit", limit, "page", page)
		mlocks, err := tx.ListLFSLocks(l.ctx, l.repo.ID, page, limit)
		if err != nil {
			return err
		}

		if len(mlocks) == limit {
			nextCursor = strconv.Itoa(page + 1)
		}

		identities := make(map[string]*domain.Identity, 0)
		for _, mlock := range mlocks {
			owner, ok := identities[mlock.IdentityID]
			if !ok {
				owner, err = tx.GetIdentityByID(l.ctx, mlock.IdentityID)
				if err != nil {
					return err
				}

				identities[mlock.IdentityID] = owner
			}

			locks = append(locks, &LFSLock{lock: mlock, owner: owner, backend: l})
		}

		return nil
	}); err != nil {
		return "", err
	}

	for _, lock := range locks {
		if err := fn(lock); err != nil {
			return "", err
		}
	}

	return nextCursor, nil
}

// Unlock implements transfer.LockBackend.
func (l *lfsLockBackend) Unlock(lock transfer.Lock) error {
	if l.op != lfs.OperationUpload {
		return fmt.Errorf("%w: unlocking needs a session opened for upload", transfer.ErrForbidden)
	}
	id, err := strconv.ParseInt(lock.ID(), 10, 64)
	if err != nil {
		return err
	}

	err = l.store.Transaction(l.ctx, func(tx domain.Store) error {
		held, err := l.lockInRepo(tx, id)
		if err != nil {
			return err
		}
		// Deleting another user's lock would remove nothing and report success.
		if held.IdentityID != l.identity.ID {
			return fs.ErrPermission
		}
		reason := LockRefusal(l.ctx, l.repo.Name, l.args[transfer.RefnameKey])
		if reason == "" && held.Refname != "" {
			reason = LockRefusal(l.ctx, l.repo.Name, held.Refname)
		}
		if reason != "" {
			return fmt.Errorf("%w: %s", transfer.ErrForbidden, reason)
		}
		return tx.DeleteLFSLockForIdentityByID(l.ctx, l.repo.ID, l.identity.ID, id)
	})
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return transfer.ErrNotFound
		}
		// The transfer library answers 403 to both, "not owned by you" to the first.
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, transfer.ErrForbidden) {
			return err
		}
		l.logger.Error("error unlocking lock", "err", err)
		return err
	}

	return nil
}

// LFSLock is a Git LFS lock object.
// It implements transfer.Lock.
type LFSLock struct {
	lock    *domain.LFSLock
	owner   *domain.Identity
	backend *lfsLockBackend
}

var _ transfer.Lock = (*LFSLock)(nil)

// AsArguments implements transfer.Lock.
func (l *LFSLock) AsArguments() []string {
	return []string{
		fmt.Sprintf("id=%s", l.ID()),
		fmt.Sprintf("path=%s", l.Path()),
		fmt.Sprintf("locked-at=%s", l.FormattedTimestamp()),
		fmt.Sprintf("ownername=%s", l.OwnerName()),
	}
}

// AsLockSpec implements transfer.Lock.
func (l *LFSLock) AsLockSpec(ownerID bool) ([]string, error) {
	id := l.ID()
	spec := []string{
		fmt.Sprintf("lock %s", id),
		fmt.Sprintf("path %s %s", id, l.Path()),
		fmt.Sprintf("locked-at %s %s", id, l.FormattedTimestamp()),
		fmt.Sprintf("ownername %s %s", id, l.OwnerName()),
	}

	if ownerID {
		who := "theirs"
		if l.lock.IdentityID == l.backend.identity.ID {
			who = "ours"
		}

		spec = append(spec, fmt.Sprintf("owner %s %s", id, who))
	}

	return spec, nil
}

// FormattedTimestamp implements transfer.Lock.
func (l *LFSLock) FormattedTimestamp() string {
	return l.lock.CreatedAt.Format(time.RFC3339)
}

// ID implements transfer.Lock.
func (l *LFSLock) ID() string {
	return strconv.FormatInt(l.lock.ID, 10)
}

// OwnerName implements transfer.Lock.
func (l *LFSLock) OwnerName() string {
	return l.owner.Username
}

// Path implements transfer.Lock.
func (l *LFSLock) Path() string {
	return l.lock.Path
}

// Unlock implements transfer.Lock.
func (l *LFSLock) Unlock() error {
	return l.backend.Unlock(l)
}
