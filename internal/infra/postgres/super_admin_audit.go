package postgres

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func createSuperAdminAudit(ctx context.Context, q querier, a *domain.SuperAdminAudit) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO super_admin_audit (id, actor_id, actor_name, auth_method, action, result, detail, policy_revision, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		a.ID, a.ActorID, a.ActorName, a.AuthMethod, a.Action, a.Result, a.Detail, a.PolicyRevision, a.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("insert super admin audit record: %w", err)
	}
	return nil
}

func listSuperAdminAudit(ctx context.Context, q querier, limit int) ([]*domain.SuperAdminAudit, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, actor_id, actor_name, auth_method, action, result, detail, policy_revision, created_at
		 FROM super_admin_audit ORDER BY created_at DESC, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list super admin audit records: %w", err)
	}
	defer rows.Close()

	var out []*domain.SuperAdminAudit
	for rows.Next() {
		var a domain.SuperAdminAudit
		var created int64
		if err := rows.Scan(&a.ID, &a.ActorID, &a.ActorName, &a.AuthMethod, &a.Action, &a.Result, &a.Detail,
			&a.PolicyRevision, &created); err != nil {
			return nil, fmt.Errorf("scan super admin audit record: %w", err)
		}
		a.CreatedAt = timeOrZero(created)
		out = append(out, &a)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) CreateSuperAdminAudit(ctx context.Context, a *domain.SuperAdminAudit) error {
	return createSuperAdminAudit(ctx, s.q(), a)
}

func (s *Store) ListSuperAdminAudit(ctx context.Context, limit int) ([]*domain.SuperAdminAudit, error) {
	return listSuperAdminAudit(ctx, s.q(), limit)
}

// txStore methods.

func (ts *txStore) CreateSuperAdminAudit(ctx context.Context, a *domain.SuperAdminAudit) error {
	return createSuperAdminAudit(ctx, ts.q(), a)
}

func (ts *txStore) ListSuperAdminAudit(ctx context.Context, limit int) ([]*domain.SuperAdminAudit, error) {
	return listSuperAdminAudit(ctx, ts.q(), limit)
}
