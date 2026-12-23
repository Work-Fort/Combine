package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

const policyColumns = `revision, policy_json, sha256, created_by, note, created_at, rolled_back_from`

func scanPolicyRevision(row *sql.Row) (*domain.PolicyRevision, error) {
	var r domain.PolicyRevision
	if err := row.Scan(&r.Revision, &r.PolicyJSON, &r.SHA256, &r.CreatedBy, &r.Note, &r.CreatedAt, &r.RolledBackFrom); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: policy revision", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("scan policy revision: %w", err)
	}
	return &r, nil
}

func getLatestPolicyRevision(ctx context.Context, q querier) (*domain.PolicyRevision, error) {
	return scanPolicyRevision(q.QueryRowContext(ctx,
		`SELECT `+policyColumns+` FROM policy_revisions ORDER BY revision DESC LIMIT 1`))
}

func getLatestPolicyRevisionNumber(ctx context.Context, q querier) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM policy_revisions`).Scan(&n)
	return n, err
}

func getPolicyRevision(ctx context.Context, q querier, revision int64) (*domain.PolicyRevision, error) {
	return scanPolicyRevision(q.QueryRowContext(ctx,
		`SELECT `+policyColumns+` FROM policy_revisions WHERE revision = $1`, revision))
}

func listPolicyRevisions(ctx context.Context, q querier) ([]*domain.PolicyRevision, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT revision, sha256, created_by, note, created_at, rolled_back_from FROM policy_revisions ORDER BY revision DESC`)
	if err != nil {
		return nil, fmt.Errorf("list policy revisions: %w", err)
	}
	defer rows.Close()

	var out []*domain.PolicyRevision
	for rows.Next() {
		var r domain.PolicyRevision
		if err := rows.Scan(&r.Revision, &r.SHA256, &r.CreatedBy, &r.Note, &r.CreatedAt, &r.RolledBackFrom); err != nil {
			return nil, fmt.Errorf("scan policy revision: %w", err)
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

func createPolicyRevision(ctx context.Context, q querier, rev *domain.PolicyRevision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO policy_revisions (revision, policy_json, sha256, created_by, note, rolled_back_from) VALUES ($1, $2, $3, $4, $5, $6)`,
		rev.Revision, rev.PolicyJSON, rev.SHA256, rev.CreatedBy, rev.Note, rev.RolledBackFrom)
	if isUniqueViolation(err) {
		return domain.ErrPolicyConflict
	}
	if err != nil {
		return fmt.Errorf("insert policy revision: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) GetLatestPolicyRevision(ctx context.Context) (*domain.PolicyRevision, error) {
	return getLatestPolicyRevision(ctx, s.q())
}

func (s *Store) GetLatestPolicyRevisionNumber(ctx context.Context) (int64, error) {
	return getLatestPolicyRevisionNumber(ctx, s.q())
}

func (s *Store) GetPolicyRevision(ctx context.Context, revision int64) (*domain.PolicyRevision, error) {
	return getPolicyRevision(ctx, s.q(), revision)
}

func (s *Store) ListPolicyRevisions(ctx context.Context) ([]*domain.PolicyRevision, error) {
	return listPolicyRevisions(ctx, s.q())
}

func (s *Store) CreatePolicyRevision(ctx context.Context, rev *domain.PolicyRevision) error {
	return createPolicyRevision(ctx, s.q(), rev)
}

// txStore methods.

func (ts *txStore) GetLatestPolicyRevision(ctx context.Context) (*domain.PolicyRevision, error) {
	return getLatestPolicyRevision(ctx, ts.q())
}

func (ts *txStore) GetLatestPolicyRevisionNumber(ctx context.Context) (int64, error) {
	return getLatestPolicyRevisionNumber(ctx, ts.q())
}

func (ts *txStore) GetPolicyRevision(ctx context.Context, revision int64) (*domain.PolicyRevision, error) {
	return getPolicyRevision(ctx, ts.q(), revision)
}

func (ts *txStore) ListPolicyRevisions(ctx context.Context) ([]*domain.PolicyRevision, error) {
	return listPolicyRevisions(ctx, ts.q())
}

func (ts *txStore) CreatePolicyRevision(ctx context.Context, rev *domain.PolicyRevision) error {
	return createPolicyRevision(ctx, ts.q(), rev)
}
