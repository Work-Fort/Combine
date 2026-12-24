package postgres

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func countForgeCIReruns(ctx context.Context, q querier, repoID int64, headSHA string) (count, maxSeq int, err error) {
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MAX(seq), 0) FROM forge_ci_reruns WHERE repo_id = $1 AND head_sha = $2`, repoID, headSHA).Scan(&count, &maxSeq); err != nil {
		return 0, 0, fmt.Errorf("count forge CI re-runs: %w", err)
	}
	return count, maxSeq, nil
}

func createForgeCIRerun(ctx context.Context, q querier, r *domain.ForgeCIRerun) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO forge_ci_reruns (repo_id, head_sha, seq, run_id, actor_id, actor_name, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		r.RepoID, r.HeadSHA, r.Seq, r.RunID, r.ActorID, r.ActorName, r.CreatedAt.Unix())
	if isUniqueViolation(err) {
		return domain.ErrForgeCIRerunConflict
	}
	if err != nil {
		return fmt.Errorf("insert forge CI re-run: %w", err)
	}
	return nil
}

func deleteForgeCIRerun(ctx context.Context, q querier, repoID int64, headSHA string, seq int) error {
	if _, err := q.ExecContext(ctx,
		`DELETE FROM forge_ci_reruns WHERE repo_id = $1 AND head_sha = $2 AND seq = $3`, repoID, headSHA, seq); err != nil {
		return fmt.Errorf("delete forge CI re-run: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) CountForgeCIReruns(ctx context.Context, repoID int64, headSHA string) (count, maxSeq int, err error) {
	return countForgeCIReruns(ctx, s.q(), repoID, headSHA)
}

func (s *Store) CreateForgeCIRerun(ctx context.Context, r *domain.ForgeCIRerun) error {
	return createForgeCIRerun(ctx, s.q(), r)
}

func (s *Store) DeleteForgeCIRerun(ctx context.Context, repoID int64, headSHA string, seq int) error {
	return deleteForgeCIRerun(ctx, s.q(), repoID, headSHA, seq)
}

// txStore methods.

func (ts *txStore) CountForgeCIReruns(ctx context.Context, repoID int64, headSHA string) (count, maxSeq int, err error) {
	return countForgeCIReruns(ctx, ts.q(), repoID, headSHA)
}

func (ts *txStore) CreateForgeCIRerun(ctx context.Context, r *domain.ForgeCIRerun) error {
	return createForgeCIRerun(ctx, ts.q(), r)
}

func (ts *txStore) DeleteForgeCIRerun(ctx context.Context, repoID int64, headSHA string, seq int) error {
	return deleteForgeCIRerun(ctx, ts.q(), repoID, headSHA, seq)
}
