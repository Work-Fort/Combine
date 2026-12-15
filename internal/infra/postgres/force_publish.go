package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func createForcePublish(ctx context.Context, q querier, p *domain.ForcePublish) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO force_publish_audit (id, actor_id, actor_name, repo, upstream_url, branch, upstream_branch, old_sha, new_sha, result, started_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		p.ID, p.ActorID, p.ActorName, p.Repo, p.UpstreamURL, p.Branch, p.UpstreamBranch, p.OldSHA, p.NewSHA, p.Result, p.StartedAt.Unix()); err != nil {
		return fmt.Errorf("insert force-publish audit record: %w", err)
	}
	return nil
}

func finishForcePublish(ctx context.Context, q querier, id, result string, at time.Time) error {
	res, err := q.ExecContext(ctx,
		`UPDATE force_publish_audit SET result = $1, finished_at = $2 WHERE id = $3`, result, at.Unix(), id)
	if err != nil {
		return fmt.Errorf("finish force-publish audit record: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%w: force-publish audit record %s", domain.ErrNotFound, id)
	}
	return nil
}

func listForcePublishes(ctx context.Context, q querier, repo string) ([]*domain.ForcePublish, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, actor_id, actor_name, repo, upstream_url, branch, upstream_branch, old_sha, new_sha, result, started_at, finished_at
		 FROM force_publish_audit WHERE repo = $1 ORDER BY started_at DESC, id`, repo)
	if err != nil {
		return nil, fmt.Errorf("list force-publish audit records: %w", err)
	}
	defer rows.Close()

	var out []*domain.ForcePublish
	for rows.Next() {
		var p domain.ForcePublish
		var started, finished int64
		if err := rows.Scan(&p.ID, &p.ActorID, &p.ActorName, &p.Repo, &p.UpstreamURL, &p.Branch, &p.UpstreamBranch,
			&p.OldSHA, &p.NewSHA, &p.Result, &started, &finished); err != nil {
			return nil, fmt.Errorf("scan force-publish audit record: %w", err)
		}
		p.StartedAt, p.FinishedAt = timeOrZero(started), timeOrZero(finished)
		out = append(out, &p)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) CreateForcePublish(ctx context.Context, p *domain.ForcePublish) error {
	return createForcePublish(ctx, s.q(), p)
}

func (s *Store) FinishForcePublish(ctx context.Context, id, result string, at time.Time) error {
	return finishForcePublish(ctx, s.q(), id, result, at)
}

func (s *Store) ListForcePublishes(ctx context.Context, repo string) ([]*domain.ForcePublish, error) {
	return listForcePublishes(ctx, s.q(), repo)
}

// txStore methods.

func (ts *txStore) CreateForcePublish(ctx context.Context, p *domain.ForcePublish) error {
	return createForcePublish(ctx, ts.q(), p)
}

func (ts *txStore) FinishForcePublish(ctx context.Context, id, result string, at time.Time) error {
	return finishForcePublish(ctx, ts.q(), id, result, at)
}

func (ts *txStore) ListForcePublishes(ctx context.Context, repo string) ([]*domain.ForcePublish, error) {
	return listForcePublishes(ctx, ts.q(), repo)
}
