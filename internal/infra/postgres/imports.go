package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ImportStore = provisioning{}

const importColumns = `id, caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key, plan_id, run_id, step_id,
	caller, provider, source_url, default_branch, repo_name, description, project_id, merge_ceiling, audience, audience_digest, run,
	state, phase, received_bytes, error_code, error_message, repo_id, revision, worker, lease_until,
	created_at, updated_at, fetched_at, staged_until, disposed_at, import_ref, grant_id, upstream_base_ref`

// CreateImport implements domain.ImportStore.
func (p provisioning) CreateImport(ctx context.Context, i *domain.RepoImport) (bool, error) {
	caller, err := json.Marshal(i.Caller)
	if err != nil {
		return false, err
	}
	res, err := p.Q.ExecContext(ctx, `INSERT INTO repo_imports (`+importColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25,
			$26, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38)
		ON CONFLICT (caller_id, actor_issuer, actor_subject, team_id, run_id, step_id) WHERE disposed_at = 0 DO NOTHING`,
		i.ID, i.CallerID, i.ActorIssuer, i.ActorSubject, i.TeamID, i.Operation, i.Key, i.PlanID, i.RunID, i.StepID,
		string(caller), i.Provider, i.SourceURL, i.DefaultBranch, i.Name, i.Description, i.ProjectID, i.Ceiling, i.Audience, i.AudienceDigest, i.Run,
		string(i.State), i.Phase, i.ReceivedBytes, i.ErrorCode, i.ErrorMessage, i.RepoID, i.Revision, i.Worker, provisioningMillis(i.LeaseUntil),
		provisioningMillis(i.CreatedAt), provisioningMillis(i.UpdatedAt), provisioningMillis(i.FetchedAt), provisioningMillis(i.StagedUntil), provisioningMillis(i.DisposedAt), i.ImportRef, i.GrantID, i.UpstreamBaseRef)
	if err != nil {
		return false, fmt.Errorf("create import: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (p provisioning) repoImport(ctx context.Context, where string, args ...any) (*domain.RepoImport, error) {
	var i domain.RepoImport
	var caller string
	var lease, created, updated, fetched, until, disposed int64
	err := p.Q.QueryRowContext(ctx, `SELECT `+importColumns+` FROM repo_imports WHERE `+where, args...).
		Scan(&i.ID, &i.CallerID, &i.ActorIssuer, &i.ActorSubject, &i.TeamID, &i.Operation, &i.Key, &i.PlanID, &i.RunID, &i.StepID,
			&caller, &i.Provider, &i.SourceURL, &i.DefaultBranch, &i.Name, &i.Description, &i.ProjectID, &i.Ceiling, &i.Audience, &i.AudienceDigest, &i.Run,
			&i.State, &i.Phase, &i.ReceivedBytes, &i.ErrorCode, &i.ErrorMessage, &i.RepoID, &i.Revision, &i.Worker, &lease,
			&created, &updated, &fetched, &until, &disposed, &i.ImportRef, &i.GrantID, &i.UpstreamBaseRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(caller), &i.Caller)
	}
	if err != nil {
		return nil, fmt.Errorf("read import: %w", err)
	}
	i.LeaseUntil, i.CreatedAt, i.UpdatedAt = fromMillis(lease), fromMillis(created), fromMillis(updated)
	i.FetchedAt, i.StagedUntil, i.DisposedAt = fromMillis(fetched), fromMillis(until), fromMillis(disposed)
	return &i, nil
}

// LockImport implements domain.ImportStore.
func (p provisioning) LockImport(ctx context.Context, id string) (*domain.RepoImport, error) {
	return p.repoImport(ctx, `id = $1`+p.ForUpdate, id)
}

// FindStepImport implements domain.ImportStore.
func (p provisioning) FindStepImport(ctx context.Context, i *domain.RepoImport) (*domain.RepoImport, error) {
	return p.repoImport(ctx, `caller_id = $1 AND actor_issuer = $2 AND actor_subject = $3 AND team_id = $4 AND run_id = $5 AND step_id = $6
		AND disposed_at = 0`, i.CallerID, i.ActorIssuer, i.ActorSubject, i.TeamID, i.RunID, i.StepID)
}

// SaveImport implements domain.ImportStore.
func (p provisioning) SaveImport(ctx context.Context, i *domain.RepoImport) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE repo_imports SET audience = $1, audience_digest = $2, state = $3, phase = $4, received_bytes = $5,
		error_code = $6, error_message = $7, repo_id = $8, revision = $9, worker = $10, lease_until = $11, updated_at = $12,
		fetched_at = $13, staged_until = $14, disposed_at = $15 WHERE id = $16`,
		i.Audience, i.AudienceDigest, string(i.State), i.Phase, i.ReceivedBytes,
		i.ErrorCode, i.ErrorMessage, i.RepoID, i.Revision, i.Worker, provisioningMillis(i.LeaseUntil), provisioningMillis(i.UpdatedAt),
		provisioningMillis(i.FetchedAt), provisioningMillis(i.StagedUntil), provisioningMillis(i.DisposedAt), i.ID)
	return one(res, err, domain.ErrNotFound)
}

// ListOpenImports implements domain.ImportStore.
func (p provisioning) ListOpenImports(ctx context.Context) ([]string, error) {
	rows, err := p.Q.QueryContext(ctx, `SELECT id FROM repo_imports WHERE disposed_at = 0 AND state <> $1 ORDER BY created_at, id`, string(domain.ImportPublished))
	if err != nil {
		return nil, fmt.Errorf("list imports: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// CountRunningImports implements domain.ImportStore.
func (p provisioning) CountRunningImports(ctx context.Context) (int, error) {
	var n int
	err := p.Q.QueryRowContext(ctx, `SELECT COUNT(*) FROM repo_imports WHERE state = $1`, string(domain.ImportRunning)).Scan(&n)
	return n, err
}
