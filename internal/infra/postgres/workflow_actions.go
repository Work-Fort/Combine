package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.WorkflowActionStore = provisioning{}

const workflowActionColumns = `id, caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key, request_hash, request, caller,
	repo_id, grant_id, work_id, state, error_code, error_message, error_head, retryable, sent_at, base_sha, result, created_at, updated_at`

// ReserveWorkflowAction implements domain.WorkflowActionStore.
func (p provisioning) ReserveWorkflowAction(ctx context.Context, a *domain.WorkflowAction) (bool, error) {
	caller, err := json.Marshal(a.Caller)
	if err != nil {
		return false, err
	}
	res, err := p.Q.ExecContext(ctx, `INSERT INTO workflow_actions (`+workflowActionColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		ON CONFLICT (caller_id, actor_issuer, actor_subject, team_id, operation, idempotency_key) DO NOTHING`,
		a.ID, a.CallerID, a.ActorIssuer, a.ActorSubject, a.TeamID, a.Operation, a.Key, a.RequestHash, a.Request, string(caller),
		a.RepoID, a.GrantID, a.Work, string(a.State), a.ErrorCode, a.ErrorMessage, a.ErrorHead, a.Retryable, provisioningMillis(a.SentAt),
		a.BaseSHA, a.Result, provisioningMillis(a.CreatedAt), provisioningMillis(a.UpdatedAt))
	if err != nil {
		return false, fmt.Errorf("reserve workflow action: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func scanWorkflowAction(row interface{ Scan(...any) error }) (*domain.WorkflowAction, error) {
	var a domain.WorkflowAction
	var caller string
	var sent, created, updated int64
	err := row.Scan(&a.ID, &a.CallerID, &a.ActorIssuer, &a.ActorSubject, &a.TeamID, &a.Operation, &a.Key, &a.RequestHash, &a.Request, &caller,
		&a.RepoID, &a.GrantID, &a.Work, &a.State, &a.ErrorCode, &a.ErrorMessage, &a.ErrorHead, &a.Retryable, &sent,
		&a.BaseSHA, &a.Result, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(caller), &a.Caller)
	}
	if err != nil {
		return nil, fmt.Errorf("read workflow action: %w", err)
	}
	a.SentAt, a.CreatedAt, a.UpdatedAt = fromMillis(sent), fromMillis(created), fromMillis(updated)
	return &a, nil
}

// GetWorkflowAction implements domain.WorkflowActionStore.
func (p provisioning) GetWorkflowAction(ctx context.Context, id string) (*domain.WorkflowAction, error) {
	return scanWorkflowAction(p.Q.QueryRowContext(ctx, `SELECT `+workflowActionColumns+` FROM workflow_actions WHERE id = $1`+p.ForUpdate, id))
}

// FindWorkflowAction implements domain.WorkflowActionStore.
func (p provisioning) FindWorkflowAction(ctx context.Context, k domain.ProvisioningKey) (*domain.WorkflowAction, error) {
	return scanWorkflowAction(p.Q.QueryRowContext(ctx, `SELECT `+workflowActionColumns+` FROM workflow_actions
		WHERE caller_id = $1 AND actor_issuer = $2 AND actor_subject = $3 AND team_id = $4 AND operation = $5 AND idempotency_key = $6`+p.ForUpdate,
		k.CallerID, k.ActorIssuer, k.ActorSubject, k.TeamID, k.Operation, k.Key))
}

// SaveWorkflowAction implements domain.WorkflowActionStore.
func (p provisioning) SaveWorkflowAction(ctx context.Context, a *domain.WorkflowAction) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE workflow_actions SET work_id = $1, state = $2, error_code = $3, error_message = $4, error_head = $5,
		retryable = $6, sent_at = $7, base_sha = $8, result = $9, updated_at = $10 WHERE id = $11`,
		a.Work, string(a.State), a.ErrorCode, a.ErrorMessage, a.ErrorHead, a.Retryable, provisioningMillis(a.SentAt), a.BaseSHA, a.Result,
		provisioningMillis(a.UpdatedAt), a.ID)
	return one(res, err, domain.ErrNotFound)
}

// ListOpenWorkflowActions implements domain.WorkflowActionStore.
func (p provisioning) ListOpenWorkflowActions(ctx context.Context) ([]*domain.WorkflowAction, error) {
	rows, err := p.Q.QueryContext(ctx, `SELECT `+workflowActionColumns+` FROM workflow_actions
		WHERE state IN ('pending', 'running', 'unknown') ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list workflow actions: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []*domain.WorkflowAction
	for rows.Next() {
		a, err := scanWorkflowAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
