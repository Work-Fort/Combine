package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func putForgeCIState(ctx context.Context, q querier, st *domain.ForgeCIState) error {
	// An older answer never replaces a newer one.
	if _, err := q.ExecContext(ctx,
		`INSERT INTO forge_ci_states (repo_id, sha, state, checked_at)
		 SELECT id, $1::TEXT, $2::TEXT, $3::BIGINT FROM repos WHERE name = $4
		 ON CONFLICT (repo_id, sha) DO UPDATE SET state = excluded.state, checked_at = excluded.checked_at
		 WHERE excluded.checked_at >= forge_ci_states.checked_at`,
		st.SHA, st.State, st.CheckedAt.Unix(), st.Repo); err != nil {
		return fmt.Errorf("store forge CI state: %w", err)
	}
	return nil
}

func listForgeCIStates(ctx context.Context, q querier, limit int) ([]*domain.ForgeCIState, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT r.name, s.sha, s.state, s.checked_at
		 FROM forge_ci_states s JOIN repos r ON r.id = s.repo_id
		 ORDER BY s.checked_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list forge CI states: %w", err)
	}
	defer rows.Close()
	var out []*domain.ForgeCIState
	for rows.Next() {
		var (
			st domain.ForgeCIState
			at int64
		)
		if err := rows.Scan(&st.Repo, &st.SHA, &st.State, &at); err != nil {
			return nil, fmt.Errorf("list forge CI states: %w", err)
		}
		st.CheckedAt = time.Unix(at, 0).UTC()
		out = append(out, &st)
	}
	return out, rows.Err()
}

func pruneForgeCIStates(ctx context.Context, q querier, before time.Time) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM forge_ci_states WHERE checked_at < $1`, before.Unix()); err != nil {
		return fmt.Errorf("prune forge CI states: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) PutForgeCIState(ctx context.Context, st *domain.ForgeCIState) error {
	return putForgeCIState(ctx, s.q(), st)
}

func (s *Store) ListForgeCIStates(ctx context.Context, limit int) ([]*domain.ForgeCIState, error) {
	return listForgeCIStates(ctx, s.q(), limit)
}

func (s *Store) PruneForgeCIStates(ctx context.Context, before time.Time) error {
	return pruneForgeCIStates(ctx, s.q(), before)
}

// txStore methods.

func (ts *txStore) PutForgeCIState(ctx context.Context, st *domain.ForgeCIState) error {
	return putForgeCIState(ctx, ts.q(), st)
}

func (ts *txStore) ListForgeCIStates(ctx context.Context, limit int) ([]*domain.ForgeCIState, error) {
	return listForgeCIStates(ctx, ts.q(), limit)
}

func (ts *txStore) PruneForgeCIStates(ctx context.Context, before time.Time) error {
	return pruneForgeCIStates(ctx, ts.q(), before)
}
