package postgres

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func createDelegationAudit(ctx context.Context, q querier, a *domain.DelegationAudit) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO delegation_audit (id, caller_id, caller_auth_method, actor_issuer, actor_subject, actor_kind, operation, team_id, project_id, target,
		   plan_id, run_id, step_id, instance_id, work_item_id, action_id, policy_revision, result, detail, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
		a.ID, a.CallerID, a.CallerAuthMethod, a.ActorIssuer, a.ActorSubject, a.ActorKind, a.Operation, a.TeamID, a.ProjectID, a.Target,
		a.PlanID, a.RunID, a.StepID, a.InstanceID, a.WorkItemID, a.ActionID, a.PolicyRevision, a.Result, a.Detail, a.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("insert delegation audit record: %w", err)
	}
	return nil
}

func listDelegationAudit(ctx context.Context, q querier, limit int) ([]*domain.DelegationAudit, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, caller_id, caller_auth_method, actor_issuer, actor_subject, actor_kind, operation, team_id, project_id, target,
		   plan_id, run_id, step_id, instance_id, work_item_id, action_id, policy_revision, result, detail, created_at
		 FROM delegation_audit ORDER BY created_at DESC, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list delegation audit records: %w", err)
	}
	defer rows.Close()

	var out []*domain.DelegationAudit
	for rows.Next() {
		var a domain.DelegationAudit
		var created int64
		if err := rows.Scan(&a.ID, &a.CallerID, &a.CallerAuthMethod, &a.ActorIssuer, &a.ActorSubject, &a.ActorKind, &a.Operation, &a.TeamID, &a.ProjectID, &a.Target,
			&a.PlanID, &a.RunID, &a.StepID, &a.InstanceID, &a.WorkItemID, &a.ActionID, &a.PolicyRevision, &a.Result, &a.Detail, &created); err != nil {
			return nil, fmt.Errorf("scan delegation audit record: %w", err)
		}
		a.CreatedAt = timeOrZero(created)
		out = append(out, &a)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) CreateDelegationAudit(ctx context.Context, a *domain.DelegationAudit) error {
	return createDelegationAudit(ctx, s.q(), a)
}

func (s *Store) ListDelegationAudit(ctx context.Context, limit int) ([]*domain.DelegationAudit, error) {
	return listDelegationAudit(ctx, s.q(), limit)
}

// txStore methods.

func (ts *txStore) CreateDelegationAudit(ctx context.Context, a *domain.DelegationAudit) error {
	return createDelegationAudit(ctx, ts.q(), a)
}

func (ts *txStore) ListDelegationAudit(ctx context.Context, limit int) ([]*domain.DelegationAudit, error) {
	return listDelegationAudit(ctx, ts.q(), limit)
}
