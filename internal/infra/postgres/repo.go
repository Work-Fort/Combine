package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func scanRepo(row interface{ Scan(dest ...any) error }) (*domain.Repo, error) {
	var r domain.Repo
	var identityID sql.NullString
	var branchesJSON, tagsJSON string
	var lastSyncAt, ceilingAt sql.NullTime
	if err := row.Scan(
		&r.ID,
		&r.Name,
		&r.ProjectName,
		&r.ProjectID,
		&r.Description,
		&r.Private,
		&r.Mirror,
		&r.Hidden,
		&identityID,
		&r.UpstreamURL,
		&branchesJSON,
		&tagsJSON,
		&r.UpstreamSyncMode,
		&r.UpstreamAllowTrunkPush,
		&lastSyncAt,
		&r.UpstreamLastSyncStatus,
		&r.UpstreamLastSyncError,
		&r.UpstreamEvents,
		&r.UpstreamReleaseWorkflow,
		&r.AllowSquashMerge,
		&r.AllowMergeCommit,
		&r.AllowRebaseMerge,
		&r.UpstreamAllowTrunkForcePush,
		&r.UpstreamByGrant,
		&r.MergeCeiling,
		&r.MergeCeilingRevision,
		&ceilingAt,
		&r.CreatedAt,
		&r.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if identityID.Valid {
		v := identityID.String
		r.IdentityID = &v
	}
	if lastSyncAt.Valid {
		t := lastSyncAt.Time
		r.UpstreamLastSyncAt = &t
	}
	if ceilingAt.Valid {
		t := ceilingAt.Time
		r.MergeCeilingUpdatedAt = &t
	}
	r.UpstreamPublicBranches = decodeJSONStringSlice(branchesJSON)
	r.UpstreamPublicTags = decodeJSONStringSlice(tagsJSON)
	if r.UpstreamSyncMode == "" {
		r.UpstreamSyncMode = domain.UpstreamSyncOff
	}
	return &r, nil
}

func decodeJSONStringSlice(raw string) []string {
	if raw == "" || raw == "null" {
		return nil
	}
	var out []string
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func encodeJSONStringSlice(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func scanRepos(rows *sql.Rows) ([]*domain.Repo, error) {
	var repos []*domain.Repo
	for rows.Next() {
		r, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		repos = append(repos, r)
	}
	return repos, rows.Err()
}

const repoColumns = `id, name, project_name, project_id, description, private, mirror, hidden, identity_id, upstream_url, upstream_public_branches, upstream_public_tags, upstream_sync_mode, upstream_allow_trunk_push, upstream_last_sync_at, upstream_last_sync_status, upstream_last_sync_error, upstream_events, upstream_release_workflow, allow_squash_merge, allow_merge_commit, allow_rebase_merge, upstream_allow_trunk_force_push, upstream_by_grant, merge_ceiling, merge_ceiling_revision, merge_ceiling_updated_at, created_at, updated_at`

func getRepoByName(ctx context.Context, q querier, name string) (*domain.Repo, error) {
	row := q.QueryRowContext(ctx, `SELECT `+repoColumns+` FROM repos WHERE name = $1`, name)
	r, err := scanRepo(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%w: %q", domain.ErrRepoNotFound, name)
	}
	return r, err
}

func getRepoByID(ctx context.Context, q querier, id int64) (*domain.Repo, error) {
	row := q.QueryRowContext(ctx, `SELECT `+repoColumns+` FROM repos WHERE id = $1`, id)
	r, err := scanRepo(row)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%w: ID %d", domain.ErrRepoNotFound, id)
	}
	return r, err
}

func setMergeCeiling(ctx context.Context, q querier, c domain.MergeCeilingChange) error {
	res, err := q.ExecContext(ctx,
		`UPDATE repos SET merge_ceiling = $1, merge_ceiling_revision = merge_ceiling_revision + 1, revision = revision + 1, merge_ceiling_updated_at = $2
		 WHERE id = $3 AND merge_ceiling_revision = $4`,
		c.Ceiling, c.At.UTC(), c.RepoID, c.ExpectedRevision)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if _, err := getRepoByID(ctx, q, c.RepoID); err != nil {
		return err
	}
	return domain.ErrMergeCeilingStale
}

func listRepos(ctx context.Context, q querier) ([]*domain.Repo, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+repoColumns+` FROM repos`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRepos(rows)
}

func listReposByIdentityID(ctx context.Context, q querier, identityID string) ([]*domain.Repo, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+repoColumns+` FROM repos WHERE identity_id = $1`, identityID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRepos(rows)
}

func releaseWorkflow(repo *domain.Repo) string {
	if repo.UpstreamReleaseWorkflow == "" {
		return domain.DefaultUpstreamReleaseWorkflow
	}
	return repo.UpstreamReleaseWorkflow
}

func createRepo(ctx context.Context, q querier, repo *domain.Repo) error {
	repo.ApplyDefaultMergePolicy()
	var id int64
	var err error
	branchesJSON := encodeJSONStringSlice(repo.UpstreamPublicBranches)
	tagsJSON := encodeJSONStringSlice(repo.UpstreamPublicTags)
	syncMode := repo.UpstreamSyncMode
	if syncMode == "" {
		syncMode = domain.UpstreamSyncOff
	}
	if repo.IdentityID != nil {
		err = q.QueryRowContext(ctx,
			`INSERT INTO repos (name, project_name, description, private, mirror, hidden, identity_id, upstream_url, upstream_public_branches, upstream_public_tags, upstream_sync_mode, upstream_allow_trunk_push, upstream_last_sync_at, upstream_last_sync_status, upstream_last_sync_error, upstream_events, upstream_release_workflow, allow_squash_merge, allow_merge_commit, allow_rebase_merge, upstream_allow_trunk_force_push, project_id, upstream_by_grant, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, NOW()) RETURNING id`,
			repo.Name, repo.ProjectName, repo.Description, repo.Private, repo.Mirror, repo.Hidden, *repo.IdentityID,
			repo.UpstreamURL, branchesJSON, tagsJSON, syncMode, repo.UpstreamAllowTrunkPush, repo.UpstreamLastSyncAt, repo.UpstreamLastSyncStatus, repo.UpstreamLastSyncError, repo.UpstreamEvents, releaseWorkflow(repo),
			repo.AllowSquashMerge, repo.AllowMergeCommit, repo.AllowRebaseMerge, repo.UpstreamAllowTrunkForcePush, repo.ProjectID, repo.UpstreamByGrant,
		).Scan(&id)
	} else {
		err = q.QueryRowContext(ctx,
			`INSERT INTO repos (name, project_name, description, private, mirror, hidden, upstream_url, upstream_public_branches, upstream_public_tags, upstream_sync_mode, upstream_allow_trunk_push, upstream_last_sync_at, upstream_last_sync_status, upstream_last_sync_error, upstream_events, upstream_release_workflow, allow_squash_merge, allow_merge_commit, allow_rebase_merge, upstream_allow_trunk_force_push, project_id, upstream_by_grant, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, NOW()) RETURNING id`,
			repo.Name, repo.ProjectName, repo.Description, repo.Private, repo.Mirror, repo.Hidden,
			repo.UpstreamURL, branchesJSON, tagsJSON, syncMode, repo.UpstreamAllowTrunkPush, repo.UpstreamLastSyncAt, repo.UpstreamLastSyncStatus, repo.UpstreamLastSyncError, repo.UpstreamEvents, releaseWorkflow(repo),
			repo.AllowSquashMerge, repo.AllowMergeCommit, repo.AllowRebaseMerge, repo.UpstreamAllowTrunkForcePush, repo.ProjectID, repo.UpstreamByGrant,
		).Scan(&id)
	}
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: %q", domain.ErrRepoExist, repo.Name)
		}
		return err
	}
	repo.ID = id
	return nil
}

// updateRepo leaves the project alone: callers may hold an old copy of the
// repository, and writing that back would give the previous team its access again.
func updateRepo(ctx context.Context, q querier, repo *domain.Repo) error {
	branchesJSON := encodeJSONStringSlice(repo.UpstreamPublicBranches)
	tagsJSON := encodeJSONStringSlice(repo.UpstreamPublicTags)
	syncMode := repo.UpstreamSyncMode
	if syncMode == "" {
		syncMode = domain.UpstreamSyncOff
	}
	_, err := q.ExecContext(ctx,
		`UPDATE repos SET name = $1, project_name = $2, description = $3, private = $4, mirror = $5, hidden = $6, identity_id = $7, upstream_url = $8, upstream_public_branches = $9, upstream_public_tags = $10, upstream_sync_mode = $11, upstream_allow_trunk_push = $12, upstream_last_sync_at = $13, upstream_last_sync_status = $14, upstream_last_sync_error = $15, upstream_events = $16, upstream_release_workflow = $17, allow_squash_merge = $18, allow_merge_commit = $19, allow_rebase_merge = $20, upstream_allow_trunk_force_push = $21, updated_at = NOW(), revision = revision + 1
		 WHERE id = $22`,
		repo.Name, repo.ProjectName, repo.Description, repo.Private, repo.Mirror, repo.Hidden, repo.IdentityID,
		repo.UpstreamURL, branchesJSON, tagsJSON, syncMode, repo.UpstreamAllowTrunkPush, repo.UpstreamLastSyncAt, repo.UpstreamLastSyncStatus, repo.UpstreamLastSyncError, repo.UpstreamEvents, releaseWorkflow(repo),
		repo.AllowSquashMerge, repo.AllowMergeCommit, repo.AllowRebaseMerge, repo.UpstreamAllowTrunkForcePush, repo.ID,
	)
	return err
}

func setRepoProject(ctx context.Context, q querier, repoID int64, projectID string) error {
	res, err := q.ExecContext(ctx, `UPDATE repos SET project_id = $1, updated_at = NOW(), revision = revision + 1 WHERE id = $2`, projectID, repoID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return domain.ErrRepoNotFound
	}
	return nil
}

func deleteRepoByName(ctx context.Context, q querier, name string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM repos WHERE name = $1`, name)
	return err
}

// Store methods.

func (s *Store) GetRepoByName(ctx context.Context, name string) (*domain.Repo, error) {
	return getRepoByName(ctx, s.q(), name)
}

func (s *Store) GetRepoByID(ctx context.Context, id int64) (*domain.Repo, error) {
	return getRepoByID(ctx, s.q(), id)
}

func (s *Store) SetMergeCeiling(ctx context.Context, change domain.MergeCeilingChange) error {
	return setMergeCeiling(ctx, s.q(), change)
}

func (s *Store) ListRepos(ctx context.Context) ([]*domain.Repo, error) {
	return listRepos(ctx, s.q())
}

func (s *Store) ListReposByIdentityID(ctx context.Context, identityID string) ([]*domain.Repo, error) {
	return listReposByIdentityID(ctx, s.q(), identityID)
}

func (s *Store) CreateRepo(ctx context.Context, repo *domain.Repo) error {
	return createRepo(ctx, s.q(), repo)
}

func (s *Store) UpdateRepo(ctx context.Context, repo *domain.Repo) error {
	return updateRepo(ctx, s.q(), repo)
}

func (s *Store) SetRepoProject(ctx context.Context, repoID int64, projectID string) error {
	return setRepoProject(ctx, s.q(), repoID, projectID)
}

func (s *Store) DeleteRepoByName(ctx context.Context, name string) error {
	return deleteRepoByName(ctx, s.q(), name)
}

// txStore methods.

func (ts *txStore) GetRepoByName(ctx context.Context, name string) (*domain.Repo, error) {
	return getRepoByName(ctx, ts.q(), name)
}

func (ts *txStore) GetRepoByID(ctx context.Context, id int64) (*domain.Repo, error) {
	return getRepoByID(ctx, ts.q(), id)
}

func (ts *txStore) SetMergeCeiling(ctx context.Context, change domain.MergeCeilingChange) error {
	return setMergeCeiling(ctx, ts.q(), change)
}

func (ts *txStore) ListRepos(ctx context.Context) ([]*domain.Repo, error) {
	return listRepos(ctx, ts.q())
}

func (ts *txStore) ListReposByIdentityID(ctx context.Context, identityID string) ([]*domain.Repo, error) {
	return listReposByIdentityID(ctx, ts.q(), identityID)
}

func (ts *txStore) CreateRepo(ctx context.Context, repo *domain.Repo) error {
	return createRepo(ctx, ts.q(), repo)
}

func (ts *txStore) UpdateRepo(ctx context.Context, repo *domain.Repo) error {
	return updateRepo(ctx, ts.q(), repo)
}

func (ts *txStore) SetRepoProject(ctx context.Context, repoID int64, projectID string) error {
	return setRepoProject(ctx, ts.q(), repoID, projectID)
}

func (ts *txStore) DeleteRepoByName(ctx context.Context, name string) error {
	return deleteRepoByName(ctx, ts.q(), name)
}
