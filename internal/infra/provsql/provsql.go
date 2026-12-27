// Package provsql has the SQL for calls on behalf of others and for conditional
// cleanup. SQLite and PostgreSQL share it: both know numbered $1 parameters, and
// times are integers.
package provsql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Querier is a database or a transaction.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Provisioning implements domain.ProvisioningStore.
type Provisioning struct {
	Q Querier
	// ForUpdate is added to a SELECT to lock its rows. SQLite needs none: its
	// transactions here take the only write lock when they begin.
	ForUpdate string
}

var _ domain.ProvisioningStore = Provisioning{}

// MarkRepoUsed implements domain.ProvisioningStore, for the stores too: whatever
// counts as a use calls it first, so that a conditional cleanup either sees the
// mark or has removed the repository already.
func MarkRepoUsed(ctx context.Context, q Querier, repoID int64) error {
	_, err := q.ExecContext(ctx, `UPDATE repos SET used = TRUE WHERE id = $1 AND NOT used`, repoID)
	return err
}

// MarkRepoChanged is MarkRepoUsed for what isn't a use but must stop a cleanup:
// LFS files, which clients send before the first push, and collaborators. A used
// repository is never cleaned up, so its row stays as it is.
func MarkRepoChanged(ctx context.Context, q Querier, repoID int64) error {
	_, err := q.ExecContext(ctx, `UPDATE repos SET revision = revision + 1 WHERE id = $1 AND NOT used`, repoID)
	return err
}

// MarkRepoNameChanged is MarkRepoChanged for the repository with this name.
func MarkRepoNameChanged(ctx context.Context, q Querier, name string) error {
	_, err := q.ExecContext(ctx, `UPDATE repos SET revision = revision + 1 WHERE name = $1 AND NOT used`, name)
	return err
}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// one fails with notFound unless exactly one row was changed.
func one(res sql.Result, err, notFound error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return notFound
}

const operationColumns = `id, caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key, request_hash,
	done, status, resource_id, revision, repo_name, project_id, result, created_at, done_at`

func (p Provisioning) operation(ctx context.Context, where string, args ...any) (*domain.ProvisioningOperation, error) {
	var op domain.ProvisioningOperation
	var created, done int64
	err := p.Q.QueryRowContext(ctx, `SELECT `+operationColumns+` FROM provisioning_operations WHERE `+where, args...).
		Scan(&op.ID, &op.CallerID, &op.ActorIssuer, &op.ActorSubject, &op.TeamID, &op.Operation, &op.Key, &op.RequestHash,
			&op.Done, &op.Status, &op.ResourceID, &op.Revision, &op.RepoName, &op.ProjectID, &op.Result, &created, &done)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read provisioning operation: %w", err)
	}
	op.CreatedAt, op.DoneAt = fromMillis(created), fromMillis(done)
	return &op, nil
}

// ReserveProvisioning implements domain.ProvisioningStore.
func (p Provisioning) ReserveProvisioning(ctx context.Context, op *domain.ProvisioningOperation) (bool, error) {
	res, err := p.Q.ExecContext(ctx, `INSERT INTO provisioning_operations
		(id, caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key, request_hash, resource_id, repo_name, project_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key) DO NOTHING`,
		op.ID, op.CallerID, op.ActorIssuer, op.ActorSubject, op.TeamID, op.Operation, op.Key, op.RequestHash,
		op.ResourceID, op.RepoName, op.ProjectID, millis(op.CreatedAt))
	if err != nil {
		return false, fmt.Errorf("reserve idempotency key: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// LockProvisioning implements domain.ProvisioningStore.
func (p Provisioning) LockProvisioning(ctx context.Context, k domain.ProvisioningKey) (*domain.ProvisioningOperation, error) {
	return p.operation(ctx, `caller_id = $1 AND actor_issuer = $2 AND actor_subject = $3 AND team_id = $4 AND operation = $5
		AND idempotency_key = $6`+p.ForUpdate, k.CallerID, k.ActorIssuer, k.ActorSubject, k.TeamID, k.Operation, k.Key)
}

// GetProvisioning implements domain.ProvisioningStore.
func (p Provisioning) GetProvisioning(ctx context.Context, id string) (*domain.ProvisioningOperation, error) {
	return p.operation(ctx, `id = $1`, id)
}

// FindProvisioning implements domain.ProvisioningStore.
func (p Provisioning) FindProvisioning(ctx context.Context, operation, resourceID string) (*domain.ProvisioningOperation, error) {
	return p.operation(ctx, `operation = $1 AND resource_id = $2 AND done`, operation, resourceID)
}

// FinishProvisioning implements domain.ProvisioningStore.
func (p Provisioning) FinishProvisioning(ctx context.Context, op *domain.ProvisioningOperation) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE provisioning_operations SET done = TRUE, status = $1, resource_id = $2, revision = $3,
		result = $4, done_at = $5 WHERE id = $6 AND NOT done`,
		op.Status, op.ResourceID, op.Revision, op.Result, millis(op.DoneAt), op.ID)
	return one(res, err, domain.ErrNotFound)
}

// ReleaseProvisioning implements domain.ProvisioningStore.
func (p Provisioning) ReleaseProvisioning(ctx context.Context, id string) error {
	_, err := p.Q.ExecContext(ctx, `DELETE FROM provisioning_operations WHERE id = $1 AND NOT done`, id)
	return err
}

// LockRepoUse implements domain.ProvisioningStore.
func (p Provisioning) LockRepoUse(ctx context.Context, repoID int64) (*domain.RepoUse, error) {
	var u domain.RepoUse
	err := p.Q.QueryRowContext(ctx, `SELECT id, name, project_id, merge_ceiling, revision, used, creator_issuer, creator_subject, provisioning_run,
		first_push_ref, first_push_sha, first_push_done FROM repos WHERE id = $1`+p.ForUpdate, repoID).
		Scan(&u.RepoID, &u.Name, &u.ProjectID, &u.Ceiling, &u.Revision, &u.Used, &u.Origin.Issuer, &u.Origin.Subject, &u.Origin.Run,
			&u.FirstPushRef, &u.FirstPushSHA, &u.FirstPushDone)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: ID %d", domain.ErrRepoNotFound, repoID)
	}
	if err != nil {
		return nil, fmt.Errorf("read use of repository: %w", err)
	}
	return &u, nil
}

// SetRepoOrigin implements domain.ProvisioningStore.
func (p Provisioning) SetRepoOrigin(ctx context.Context, repoID int64, o domain.RepoOrigin) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE repos SET creator_issuer = $1, creator_subject = $2, provisioning_run = $3,
		used = FALSE, revision = 1 WHERE id = $4`, o.Issuer, o.Subject, o.Run, repoID)
	return one(res, err, domain.ErrRepoNotFound)
}

// MarkRepoUsed implements domain.ProvisioningStore.
func (p Provisioning) MarkRepoUsed(ctx context.Context, repoID int64) error {
	return MarkRepoUsed(ctx, p.Q, repoID)
}

// ClaimFirstPush implements domain.ProvisioningStore.
func (p Provisioning) ClaimFirstPush(ctx context.Context, repoID int64, ref, sha string) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE repos SET first_push_ref = $1, first_push_sha = $2, used = TRUE WHERE id = $3`, ref, sha, repoID)
	return one(res, err, domain.ErrRepoNotFound)
}

// FinishFirstPush implements domain.ProvisioningStore.
func (p Provisioning) FinishFirstPush(ctx context.Context, repoID int64) error {
	_, err := p.Q.ExecContext(ctx, `UPDATE repos SET first_push_done = TRUE WHERE id = $1 AND first_push_ref <> '' AND NOT first_push_done`, repoID)
	return err
}

// CreateRunWebhook implements domain.ProvisioningStore.
func (p Provisioning) CreateRunWebhook(ctx context.Context, w *domain.Webhook) (int64, error) {
	var id int64
	err := p.Q.QueryRowContext(ctx, `INSERT INTO webhooks (repo_id, url, content_type, format, active, updated_at)
		VALUES ($1, $2, $3, $4, $5, CURRENT_TIMESTAMP) ON CONFLICT (repo_id, url) DO NOTHING RETURNING id`,
		w.RepoID, w.URL, w.ContentType, w.Format, w.Active).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: webhook", domain.ErrAlreadyExists)
	}
	return id, err
}

// LockWebhookUse implements domain.ProvisioningStore.
func (p Provisioning) LockWebhookUse(ctx context.Context, id int64) (*domain.WebhookUse, error) {
	var w domain.WebhookUse
	err := p.Q.QueryRowContext(ctx, `SELECT id, repo_id, revision FROM webhooks WHERE id = $1`+p.ForUpdate, id).Scan(&w.ID, &w.RepoID, &w.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: webhook id %d", domain.ErrNotFound, id)
	}
	return &w, err
}

// DeleteRunWebhook implements domain.ProvisioningStore.
func (p Provisioning) DeleteRunWebhook(ctx context.Context, id int64) error {
	res, err := p.Q.ExecContext(ctx, `DELETE FROM webhooks WHERE id = $1`, id)
	return one(res, err, domain.ErrNotFound)
}
