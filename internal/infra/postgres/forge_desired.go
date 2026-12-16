package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

const forgeDesiredColumns = `repo_id, revision, settings_json, created_by, note, created_at`

func scanForgeDesired(scan func(...any) error) (*domain.ForgeDesiredRevision, error) {
	var r domain.ForgeDesiredRevision
	var created int64
	if err := scan(&r.RepoID, &r.Revision, &r.SettingsJSON, &r.CreatedBy, &r.Note, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("%w: forge desired settings", domain.ErrNotFound)
		}
		return nil, fmt.Errorf("scan forge desired settings: %w", err)
	}
	r.CreatedAt = timeOrZero(created)
	return &r, nil
}

func getLatestForgeDesired(ctx context.Context, q querier, repoID int64) (*domain.ForgeDesiredRevision, error) {
	return scanForgeDesired(q.QueryRowContext(ctx,
		`SELECT `+forgeDesiredColumns+` FROM forge_desired_revisions WHERE repo_id = $1 ORDER BY revision DESC LIMIT 1`, repoID).Scan)
}

func listForgeDesiredRevisions(ctx context.Context, q querier, repoID int64) ([]*domain.ForgeDesiredRevision, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+forgeDesiredColumns+` FROM forge_desired_revisions WHERE repo_id = $1 ORDER BY revision DESC`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list forge desired settings: %w", err)
	}
	defer rows.Close()
	var out []*domain.ForgeDesiredRevision
	for rows.Next() {
		r, err := scanForgeDesired(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func createForgeDesiredRevision(ctx context.Context, q querier, rev *domain.ForgeDesiredRevision) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO forge_desired_revisions (`+forgeDesiredColumns+`) VALUES ($1, $2, $3, $4, $5, $6)`,
		rev.RepoID, rev.Revision, rev.SettingsJSON, rev.CreatedBy, rev.Note, rev.CreatedAt.Unix())
	if isUniqueViolation(err) {
		return domain.ErrForgeDesiredConflict
	}
	if err != nil {
		return fmt.Errorf("insert forge desired settings: %w", err)
	}
	return nil
}

func listForgeDesiredRepoIDs(ctx context.Context, q querier) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT repo_id FROM forge_desired_revisions ORDER BY repo_id`)
	if err != nil {
		return nil, fmt.Errorf("list repos with forge desired settings: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) GetLatestForgeDesired(ctx context.Context, repoID int64) (*domain.ForgeDesiredRevision, error) {
	return getLatestForgeDesired(ctx, s.q(), repoID)
}

func (s *Store) ListForgeDesiredRevisions(ctx context.Context, repoID int64) ([]*domain.ForgeDesiredRevision, error) {
	return listForgeDesiredRevisions(ctx, s.q(), repoID)
}

func (s *Store) CreateForgeDesiredRevision(ctx context.Context, rev *domain.ForgeDesiredRevision) error {
	return createForgeDesiredRevision(ctx, s.q(), rev)
}

func (s *Store) ListForgeDesiredRepoIDs(ctx context.Context) ([]int64, error) {
	return listForgeDesiredRepoIDs(ctx, s.q())
}

// txStore methods.

func (ts *txStore) GetLatestForgeDesired(ctx context.Context, repoID int64) (*domain.ForgeDesiredRevision, error) {
	return getLatestForgeDesired(ctx, ts.q(), repoID)
}

func (ts *txStore) ListForgeDesiredRevisions(ctx context.Context, repoID int64) ([]*domain.ForgeDesiredRevision, error) {
	return listForgeDesiredRevisions(ctx, ts.q(), repoID)
}

func (ts *txStore) CreateForgeDesiredRevision(ctx context.Context, rev *domain.ForgeDesiredRevision) error {
	return createForgeDesiredRevision(ctx, ts.q(), rev)
}

func (ts *txStore) ListForgeDesiredRepoIDs(ctx context.Context) ([]int64, error) {
	return listForgeDesiredRepoIDs(ctx, ts.q())
}
