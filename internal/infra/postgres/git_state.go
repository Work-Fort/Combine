package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// gitState implements domain.GitStateStore on a database or a transaction.
type gitState struct {
	DB querier
	// Begin is nil if DB is a transaction.
	Begin func(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

var _ domain.GitStateStore = gitState{}

// atomic runs fn in a transaction: in the one of g, or else in a new one.
func (g gitState) atomic(ctx context.Context, fn func(gitState) error) error {
	if g.Begin == nil {
		return fn(g)
	}
	tx, err := g.Begin(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	if err := fn(gitState{DB: tx}); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// lock returns the state of a repository and keeps others from changing anything of
// it until the transaction ends. The update takes the lock, although it changes nothing.
func (g gitState) lock(ctx context.Context, repoID int64) (*domain.GitRepoState, error) {
	s, err := scanGitRepoState(g.DB.QueryRowContext(ctx,
		`UPDATE git_repo_state SET updated_at = updated_at WHERE repo_id = $1 RETURNING `+gitRepoStateColumns, repoID))
	if err != nil {
		return nil, fmt.Errorf("lock git repository: %w", err)
	}
	return s, nil
}

// fence is lock for a change that was prepared for a generation.
func (g gitState) fence(ctx context.Context, repoID, generation int64) (*domain.GitRepoState, error) {
	s, err := g.lock(ctx, repoID)
	if err != nil {
		return nil, err
	}
	if !s.DeletedAt.IsZero() {
		return nil, domain.ErrGitRepoDeleted
	}
	if s.Generation != generation {
		return nil, domain.ErrGitGenerationStale
	}
	return s, nil
}

func (g gitState) exec(ctx context.Context, what, query string, args ...any) (int64, error) {
	res, err := g.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", what, err)
	}
	return res.RowsAffected()
}

const gitRepoStateColumns = `repo_id, generation, manifest_version, head_target, deleted_at, updated_at, last_modified, lfs_url`

func scanGitRepoState(row *sql.Row) (*domain.GitRepoState, error) {
	var s domain.GitRepoState
	var deleted, updated, modified int64
	err := row.Scan(&s.RepoID, &s.Generation, &s.ManifestVersion, &s.HeadTarget, &deleted, &updated, &modified, &s.LFSURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if deleted != 0 {
		s.DeletedAt = time.UnixMilli(deleted).UTC()
	}
	if modified != 0 {
		s.LastModified = time.UnixMilli(modified).UTC()
	}
	s.UpdatedAt = time.UnixMilli(updated).UTC()
	return &s, nil
}

// CreateGitRepoState implements domain.GitStateStore.
func (g gitState) CreateGitRepoState(ctx context.Context, repoID int64, headTarget string) error {
	if !domain.ValidGitRefName(headTarget) {
		return fmt.Errorf("%w: HEAD %q", domain.ErrInvalidGitState, headTarget)
	}
	n, err := g.exec(ctx, "create git repository", `INSERT INTO git_repo_state (repo_id, generation, manifest_version, head_target, updated_at)
		VALUES ($1, 1, 0, $2, $3) ON CONFLICT DO NOTHING`, repoID, headTarget, time.Now().UnixMilli())
	if err == nil && n == 0 {
		return domain.ErrAlreadyExists
	}
	return err
}

// GetGitRepoState implements domain.GitStateStore.
func (g gitState) GetGitRepoState(ctx context.Context, repoID int64) (*domain.GitRepoState, error) {
	s, err := scanGitRepoState(g.DB.QueryRowContext(ctx, `SELECT `+gitRepoStateColumns+` FROM git_repo_state WHERE repo_id = $1`, repoID))
	if err != nil {
		return nil, fmt.Errorf("get git repository: %w", err)
	}
	return s, nil
}

// SetGitHead implements domain.GitStateStore.
func (g gitState) SetGitHead(ctx context.Context, repoID, generation int64, target string) error {
	if !domain.ValidGitRefName(target) {
		return fmt.Errorf("%w: HEAD %q", domain.ErrInvalidGitState, target)
	}
	return g.atomic(ctx, func(g gitState) error {
		if _, err := g.fence(ctx, repoID, generation); err != nil {
			return err
		}
		_, err := g.exec(ctx, "set HEAD", `UPDATE git_repo_state SET head_target = $1, updated_at = $2 WHERE repo_id = $3`,
			target, time.Now().UnixMilli(), repoID)
		return err
	})
}

// SetGitLastModified implements domain.GitStateStore.
func (g gitState) SetGitLastModified(ctx context.Context, repoID, generation int64, at time.Time) error {
	return g.atomic(ctx, func(g gitState) error {
		if _, err := g.fence(ctx, repoID, generation); err != nil {
			return err
		}
		_, err := g.exec(ctx, "set time of last change", `UPDATE git_repo_state SET last_modified = $1 WHERE repo_id = $2`, at.UnixMilli(), repoID)
		return err
	})
}

// SetGitLFSURL implements domain.GitStateStore.
func (g gitState) SetGitLFSURL(ctx context.Context, repoID, generation int64, url string) error {
	return g.atomic(ctx, func(g gitState) error {
		if _, err := g.fence(ctx, repoID, generation); err != nil {
			return err
		}
		_, err := g.exec(ctx, "set LFS endpoint", `UPDATE git_repo_state SET lfs_url = $1 WHERE repo_id = $2`, url, repoID)
		return err
	})
}

// DeleteGitRepoState implements domain.GitStateStore.
func (g gitState) DeleteGitRepoState(ctx context.Context, repoID int64) error {
	return g.atomic(ctx, func(g gitState) error {
		s, err := g.lock(ctx, repoID)
		if err != nil || !s.DeletedAt.IsZero() {
			return err
		}
		now := time.Now().UnixMilli()
		for _, column := range []string{"pack_key", "idx_key"} {
			if _, err := g.exec(ctx, "queue packs for deletion", `INSERT INTO object_deletions (storage_key, repo_id, created_at)
				SELECT `+column+`, repo_id, $1 FROM git_packs WHERE repo_id = $2 ON CONFLICT DO NOTHING`, now, repoID); err != nil {
				return err
			}
		}
		if _, err := g.exec(ctx, "delete packs", `DELETE FROM git_packs WHERE repo_id = $1`, repoID); err != nil {
			return err
		}
		if _, err := g.exec(ctx, "delete refs", `DELETE FROM git_refs WHERE repo_id = $1`, repoID); err != nil {
			return err
		}
		_, err = g.exec(ctx, "delete git repository", `UPDATE git_repo_state SET deleted_at = $1, updated_at = $1,
			manifest_version = manifest_version + 1 WHERE repo_id = $2`, now, repoID)
		return err
	})
}

// GetGitRef implements domain.GitStateStore.
func (g gitState) GetGitRef(ctx context.Context, repoID int64, name string) (*domain.GitRef, error) {
	r := domain.GitRef{Name: name}
	var updated int64
	err := g.DB.QueryRowContext(ctx, `SELECT oid, updated_at FROM git_refs WHERE repo_id = $1 AND name = $2`, repoID, name).Scan(&r.OID, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrReferenceNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("get ref: %w", err)
	}
	r.UpdatedAt = time.UnixMilli(updated).UTC()
	return &r, nil
}

// ListGitRefs implements domain.GitStateStore.
func (g gitState) ListGitRefs(ctx context.Context, repoID int64) ([]domain.GitRef, error) {
	return g.refs(ctx, `SELECT name, oid, updated_at FROM git_refs WHERE repo_id = $1 ORDER BY name`, repoID)
}

func (g gitState) refs(ctx context.Context, query string, args ...any) ([]domain.GitRef, error) {
	rows, err := g.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list refs: %w", err)
	}
	defer rows.Close()
	var refs []domain.GitRef
	for rows.Next() {
		var r domain.GitRef
		var updated int64
		if err := rows.Scan(&r.Name, &r.OID, &updated); err != nil {
			return nil, fmt.Errorf("scan ref: %w", err)
		}
		r.UpdatedAt = time.UnixMilli(updated).UTC()
		refs = append(refs, r)
	}
	return refs, rows.Err()
}

// CompareAndSwapRefs implements domain.GitStateStore. It writes only after all checks,
// so it also changes nothing if it fails in a transaction that goes on.
func (g gitState) CompareAndSwapRefs(ctx context.Context, change domain.GitRefChange) error {
	if err := change.Validate(); err != nil {
		return err
	}
	return g.atomic(ctx, func(g gitState) error {
		if _, err := g.fence(ctx, change.RepoID, change.Generation); err != nil {
			return err
		}
		for _, u := range change.Updates {
			actual := domain.ZeroOID
			r, err := g.GetGitRef(ctx, change.RepoID, u.Name)
			if err == nil {
				actual = r.OID
			} else if !errors.Is(err, domain.ErrReferenceNotExist) {
				return err
			}
			if actual != u.Old {
				return &domain.GitRefConflictError{Name: u.Name, Expected: u.Old, Actual: actual}
			}
		}
		if err := g.checkRefNames(ctx, change); err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		for _, u := range change.Updates {
			var err error
			switch {
			case u.New == domain.ZeroOID:
				_, err = g.exec(ctx, "delete ref", `DELETE FROM git_refs WHERE repo_id = $1 AND name = $2`, change.RepoID, u.Name)
			case u.Old == domain.ZeroOID:
				_, err = g.exec(ctx, "create ref", `INSERT INTO git_refs (repo_id, name, oid, updated_at) VALUES ($1, $2, $3, $4)`,
					change.RepoID, u.Name, u.New, now)
			default:
				_, err = g.exec(ctx, "update ref", `UPDATE git_refs SET oid = $1, updated_at = $2 WHERE repo_id = $3 AND name = $4`,
					u.New, now, change.RepoID, u.Name)
			}
			if err != nil {
				return err
			}
		}
		_, err := g.exec(ctx, "touch git repository", `UPDATE git_repo_state SET updated_at = $1 WHERE repo_id = $2`, now, change.RepoID)
		return err
	})
}

// checkRefNames refuses new refs whose name is a directory of another ref, or the
// other way round, as they are after the change.
func (g gitState) checkRefNames(ctx context.Context, change domain.GitRefChange) error {
	after := make(map[string]bool, len(change.Updates)) // whether a changed ref exists then
	for _, u := range change.Updates {
		after[u.Name] = u.New != domain.ZeroOID
	}
	for _, u := range change.Updates {
		if u.Old != domain.ZeroOID {
			continue
		}
		for dir := u.Name; ; {
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
			exists, changed := after[dir]
			if !changed {
				_, err := g.GetGitRef(ctx, change.RepoID, dir)
				if err != nil && !errors.Is(err, domain.ErrReferenceNotExist) {
					return err
				}
				exists = err == nil
			}
			if exists {
				return &domain.GitRefConflictError{Name: u.Name, Other: dir}
			}
		}
		// The names below u.Name/ sort before u.Name0, as 0 comes after /. New refs
		// among them find u.Name in the loop above.
		below, err := g.refs(ctx, `SELECT name, oid, updated_at FROM git_refs WHERE repo_id = $1 AND name > $2 AND name < $3`,
			change.RepoID, u.Name+"/", u.Name+"0")
		if err != nil {
			return err
		}
		for _, r := range below {
			if exists, changed := after[r.Name]; exists || !changed {
				return &domain.GitRefConflictError{Name: u.Name, Other: r.Name}
			}
		}
	}
	return nil
}

// PublishGitPack implements domain.GitStateStore.
func (g gitState) PublishGitPack(ctx context.Context, p *domain.GitPack) error {
	if err := p.Validate(); err != nil {
		return err
	}
	return g.atomic(ctx, func(g gitState) error {
		s, err := g.fence(ctx, p.RepoID, p.Generation)
		if err != nil {
			return err
		}
		var queued int
		if err := g.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM object_deletions WHERE storage_key IN ($1, $2)`,
			p.PackKey, p.IdxKey).Scan(&queued); err != nil {
			return fmt.Errorf("find queued deletions: %w", err)
		}
		if queued != 0 {
			return domain.ErrObjectDeletionQueued
		}
		now, version := time.Now().UnixMilli(), s.ManifestVersion+1
		n, err := g.exec(ctx, "publish pack", `INSERT INTO git_packs (`+gitPackColumns+`)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) ON CONFLICT DO NOTHING`,
			p.RepoID, p.Generation, p.ID, p.PackKey, p.IdxKey, p.Size, p.ObjectCount, domain.GitPackLive, version, now)
		if err != nil {
			return err
		}
		if n == 0 {
			return domain.ErrAlreadyExists
		}
		if _, err := g.exec(ctx, "update manifest version", `UPDATE git_repo_state SET manifest_version = $1, updated_at = $2 WHERE repo_id = $3`,
			version, now, p.RepoID); err != nil {
			return err
		}
		p.State, p.ManifestVersion, p.CreatedAt = domain.GitPackLive, version, time.UnixMilli(now).UTC()
		return nil
	})
}

const gitPackColumns = `repo_id, generation, pack_id, pack_key, idx_key, size_bytes, object_count, state, manifest_version, created_at`

// ListGitPacks implements domain.GitStateStore.
func (g gitState) ListGitPacks(ctx context.Context, repoID, generation int64) ([]domain.GitPack, error) {
	rows, err := g.DB.QueryContext(ctx, `SELECT `+gitPackColumns+` FROM git_packs
		WHERE repo_id = $1 AND generation = $2 AND state = $3 ORDER BY manifest_version DESC, pack_id`, repoID, generation, domain.GitPackLive)
	if err != nil {
		return nil, fmt.Errorf("list packs: %w", err)
	}
	defer rows.Close()
	var packs []domain.GitPack
	for rows.Next() {
		var p domain.GitPack
		var created int64
		if err := rows.Scan(&p.RepoID, &p.Generation, &p.ID, &p.PackKey, &p.IdxKey, &p.Size, &p.ObjectCount,
			&p.State, &p.ManifestVersion, &created); err != nil {
			return nil, fmt.Errorf("scan pack: %w", err)
		}
		p.CreatedAt = time.UnixMilli(created).UTC()
		packs = append(packs, p)
	}
	return packs, rows.Err()
}

func gitStagingKeys(keys []string) string {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys) //nolint:errchkjson // strings only
	return string(b)
}

// CreateGitPendingPush implements domain.GitStateStore.
func (g gitState) CreateGitPendingPush(ctx context.Context, p *domain.GitPendingPush) error {
	now := time.Now().UnixMilli()
	n, err := g.exec(ctx, "create pending push", `INSERT INTO git_pending_pushes (`+gitPendingPushColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $7) ON CONFLICT DO NOTHING`,
		p.ID, p.RepoID, p.Generation, p.ReservationID, gitStagingKeys(p.StagingKeys), p.State, now)
	if err != nil {
		return err
	}
	if n == 0 {
		return domain.ErrAlreadyExists
	}
	p.CreatedAt = time.UnixMilli(now).UTC()
	p.UpdatedAt = p.CreatedAt
	return nil
}

const gitPendingPushColumns = `push_id, repo_id, generation, reservation_id, staging_keys_json, state, created_at, updated_at`

func (g gitState) pendingPushes(ctx context.Context, where string, args ...any) ([]domain.GitPendingPush, error) {
	rows, err := g.DB.QueryContext(ctx, `SELECT `+gitPendingPushColumns+` FROM git_pending_pushes `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list pending pushes: %w", err)
	}
	defer rows.Close()
	var pushes []domain.GitPendingPush
	for rows.Next() {
		var p domain.GitPendingPush
		var keys string
		var created, updated int64
		if err := rows.Scan(&p.ID, &p.RepoID, &p.Generation, &p.ReservationID, &keys, &p.State, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan pending push: %w", err)
		}
		if err := json.Unmarshal([]byte(keys), &p.StagingKeys); err != nil {
			return nil, fmt.Errorf("staging keys of push %s: %w", p.ID, err)
		}
		p.CreatedAt, p.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
		pushes = append(pushes, p)
	}
	return pushes, rows.Err()
}

// GetGitPendingPush implements domain.GitStateStore.
func (g gitState) GetGitPendingPush(ctx context.Context, id string) (*domain.GitPendingPush, error) {
	pushes, err := g.pendingPushes(ctx, `WHERE push_id = $1`, id)
	if err != nil {
		return nil, err
	}
	if len(pushes) == 0 {
		return nil, domain.ErrNotFound
	}
	return &pushes[0], nil
}

// UpdateGitPendingPush implements domain.GitStateStore.
func (g gitState) UpdateGitPendingPush(ctx context.Context, p *domain.GitPendingPush, from domain.GitPushState) error {
	now := time.Now().UnixMilli()
	n, err := g.exec(ctx, "update pending push", `UPDATE git_pending_pushes SET state = $1, reservation_id = $2, staging_keys_json = $3,
		updated_at = $4 WHERE push_id = $5 AND state = $6`, p.State, p.ReservationID, gitStagingKeys(p.StagingKeys), now, p.ID, from)
	if err != nil {
		return err
	}
	if n == 0 {
		return domain.ErrGitPushStateChanged
	}
	p.UpdatedAt = time.UnixMilli(now).UTC()
	return nil
}

// ListGitPendingPushes implements domain.GitStateStore.
func (g gitState) ListGitPendingPushes(ctx context.Context, before time.Time, limit int) ([]domain.GitPendingPush, error) {
	return g.pendingPushes(ctx, `WHERE updated_at < $1 ORDER BY updated_at, push_id LIMIT $2`, before.UnixMilli(), limit)
}

// DeleteGitPendingPush implements domain.GitStateStore.
func (g gitState) DeleteGitPendingPush(ctx context.Context, id string) error {
	_, err := g.exec(ctx, "delete pending push", `DELETE FROM git_pending_pushes WHERE push_id = $1`, id)
	return err
}

// QueueObjectDeletions implements domain.GitStateStore.
func (g gitState) QueueObjectDeletions(ctx context.Context, repoID int64, keys []string) error {
	return g.atomic(ctx, func(g gitState) error {
		now := time.Now().UnixMilli()
		for _, key := range keys {
			if _, err := g.exec(ctx, "queue deletion", `INSERT INTO object_deletions (storage_key, repo_id, created_at)
				VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, key, repoID, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListObjectDeletions implements domain.GitStateStore.
func (g gitState) ListObjectDeletions(ctx context.Context, limit int) ([]domain.ObjectDeletion, error) {
	rows, err := g.DB.QueryContext(ctx, `SELECT id, storage_key, repo_id, attempts, last_error, created_at
		FROM object_deletions ORDER BY attempts, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list deletions: %w", err)
	}
	defer rows.Close()
	var deletions []domain.ObjectDeletion
	for rows.Next() {
		var d domain.ObjectDeletion
		var created int64
		if err := rows.Scan(&d.ID, &d.StorageKey, &d.RepoID, &d.Attempts, &d.LastError, &created); err != nil {
			return nil, fmt.Errorf("scan deletion: %w", err)
		}
		d.CreatedAt = time.UnixMilli(created).UTC()
		deletions = append(deletions, d)
	}
	return deletions, rows.Err()
}

// FailObjectDeletion implements domain.GitStateStore.
func (g gitState) FailObjectDeletion(ctx context.Context, id int64, reason string) error {
	_, err := g.exec(ctx, "record failed deletion", `UPDATE object_deletions SET attempts = attempts + 1, last_error = $1 WHERE id = $2`, reason, id)
	return err
}

// FinishObjectDeletion implements domain.GitStateStore.
func (g gitState) FinishObjectDeletion(ctx context.Context, id int64) error {
	_, err := g.exec(ctx, "finish deletion", `DELETE FROM object_deletions WHERE id = $1`, id)
	return err
}
