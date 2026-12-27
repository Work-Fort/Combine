package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Work-Fort/Combine/internal/domain"
)

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOrZero(sec int64) time.Time {
	if sec == 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0).UTC()
}

func ensureUpstreamFeed(ctx context.Context, q querier, repoID int64) (*domain.UpstreamFeed, error) {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO upstream_feeds (repo_id, feed_id) VALUES ($1, $2) ON CONFLICT (repo_id) DO NOTHING`,
		repoID, uuid.NewString()); err != nil {
		return nil, fmt.Errorf("create upstream feed: %w", err)
	}
	f := &domain.UpstreamFeed{RepoID: repoID}
	if err := q.QueryRowContext(ctx,
		`SELECT feed_id, version FROM upstream_feeds WHERE repo_id = $1`, repoID).Scan(&f.FeedID, &f.Version); err != nil {
		return nil, fmt.Errorf("get upstream feed: %w", err)
	}
	return f, nil
}

func deleteUpstreamFeed(ctx context.Context, q querier, repoID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM upstream_feeds WHERE repo_id = $1`, repoID)
	return err
}

func listUpstreamPollStates(ctx context.Context, q querier, repoID int64) ([]*domain.UpstreamPollState, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT source, state, status, error, last_poll_at, last_success_at
		 FROM upstream_poll_state WHERE repo_id = $1 ORDER BY source`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list upstream poll states: %w", err)
	}
	defer rows.Close()

	var out []*domain.UpstreamPollState
	for rows.Next() {
		var s domain.UpstreamPollState
		var poll, success int64
		if err := rows.Scan(&s.Source, &s.State, &s.Status, &s.Error, &poll, &success); err != nil {
			return nil, fmt.Errorf("scan upstream poll state: %w", err)
		}
		s.LastPollAt, s.LastSuccessAt = timeOrZero(poll), timeOrZero(success)
		out = append(out, &s)
	}
	return out, rows.Err()
}

func getUpstreamItem(ctx context.Context, q querier, repoID int64, kind, key string) (*domain.UpstreamItem, error) {
	it := &domain.UpstreamItem{Kind: kind, Key: key}
	err := q.QueryRowContext(ctx,
		`SELECT data, active FROM upstream_items WHERE repo_id = $1 AND kind = $2 AND item_key = $3`,
		repoID, kind, key).Scan(&it.Data, &it.Active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: upstream item %s %s", domain.ErrNotFound, kind, key)
	}
	if err != nil {
		return nil, fmt.Errorf("get upstream item: %w", err)
	}
	return it, nil
}

func listActiveUpstreamItems(ctx context.Context, q querier, repoID int64, kind string) ([]*domain.UpstreamItem, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT item_key, data FROM upstream_items WHERE repo_id = $1 AND kind = $2 AND active ORDER BY item_key`,
		repoID, kind)
	if err != nil {
		return nil, fmt.Errorf("list upstream items: %w", err)
	}
	defer rows.Close()

	var out []*domain.UpstreamItem
	for rows.Next() {
		it := &domain.UpstreamItem{Kind: kind, Active: true}
		if err := rows.Scan(&it.Key, &it.Data); err != nil {
			return nil, fmt.Errorf("scan upstream item: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func commitUpstreamPoll(ctx context.Context, q querier, c *domain.UpstreamPollCommit) error {
	// This update takes the feed's write lock until commit, so sequence
	// numbers become visible to readers in order.
	res, err := q.ExecContext(ctx,
		`UPDATE upstream_feeds SET version = version + 1 WHERE repo_id = $1 AND feed_id = $2 AND version = $3`,
		c.Feed.RepoID, c.Feed.FeedID, c.Feed.Version)
	if err != nil {
		return fmt.Errorf("lock upstream feed: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return domain.ErrUpstreamFeedChanged
	}

	var seq int64
	if err := q.QueryRowContext(ctx,
		`SELECT last_seq FROM upstream_feeds WHERE repo_id = $1`, c.Feed.RepoID).Scan(&seq); err != nil {
		return fmt.Errorf("read upstream feed: %w", err)
	}
	recorded := c.RecordedAt.Unix()
	for _, e := range c.Events {
		res, err := q.ExecContext(ctx,
			`INSERT INTO upstream_events (repo_id, seq, event_id, source, upstream_repo, type, action, result, occurred_at, recorded_at, backfill, actor, author_association, url, title, commit_sha, branch, head_repo, number, run_id, run_attempt, tag, target_branch, upstream_repo_id, head_repo_id, merge_sha)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26)
			 ON CONFLICT (repo_id, event_id) DO NOTHING`,
			c.Feed.RepoID, seq+1, e.ID, e.Source, e.UpstreamRepo, e.Type, e.Action, e.Result, unixOrZero(e.OccurredAt), recorded, e.Backfill,
			e.Actor, e.AuthorAssociation, e.URL, e.Title, e.CommitSHA, e.Branch, e.HeadRepo, e.Number, e.RunID, e.RunAttempt, e.Tag, e.TargetBranch, e.UpstreamRepoID, e.HeadRepoID, e.MergeSHA)
		if err != nil {
			return fmt.Errorf("insert upstream event: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		e.Seq = 0
		if n == 1 {
			e.Seq = seq + 1
		}
		seq += n
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE upstream_feeds SET last_seq = $1 WHERE repo_id = $2`, seq, c.Feed.RepoID); err != nil {
		return fmt.Errorf("advance upstream feed: %w", err)
	}

	for _, it := range c.Items {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO upstream_items (repo_id, kind, item_key, data, active, updated_at) VALUES ($1, $2, $3, $4, $5, $6)
			 ON CONFLICT (repo_id, kind, item_key) DO UPDATE SET data = excluded.data, active = excluded.active, updated_at = excluded.updated_at`,
			c.Feed.RepoID, it.Kind, it.Key, it.Data, it.Active, recorded); err != nil {
			return fmt.Errorf("store upstream item: %w", err)
		}
	}

	s := c.State
	if _, err := q.ExecContext(ctx,
		`INSERT INTO upstream_poll_state (repo_id, source, state, status, error, last_poll_at, last_success_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (repo_id, source) DO UPDATE SET state = excluded.state, status = excluded.status, error = excluded.error,
		   last_poll_at = excluded.last_poll_at, last_success_at = excluded.last_success_at`,
		c.Feed.RepoID, s.Source, s.State, s.Status, s.Error, unixOrZero(s.LastPollAt), unixOrZero(s.LastSuccessAt)); err != nil {
		return fmt.Errorf("store upstream poll state: %w", err)
	}
	return nil
}

// listUpstreamEvents must run on a transaction with a stable snapshot.
func listUpstreamEvents(ctx context.Context, q querier, repoID, after int64, limit int) (*domain.UpstreamEventPage, error) {
	page := &domain.UpstreamEventPage{Events: []*domain.UpstreamEvent{}, NextAfter: after}
	err := q.QueryRowContext(ctx,
		`SELECT feed_id, last_seq, (SELECT COALESCE(MIN(seq), 0) FROM upstream_events e WHERE e.repo_id = f.repo_id)
		 FROM upstream_feeds f WHERE repo_id = $1`, repoID).Scan(&page.FeedID, &page.LatestSeq, &page.OldestSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return page, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get upstream feed: %w", err)
	}

	rows, err := q.QueryContext(ctx,
		`SELECT e.seq, e.event_id, e.source, r.name, e.upstream_repo, e.type, e.action, e.result, e.occurred_at, e.recorded_at, e.backfill, e.actor, e.author_association, e.url, e.title, e.commit_sha, e.branch, e.head_repo, e.number, e.run_id, e.run_attempt, e.tag, COALESCE(e.target_branch, ''), e.upstream_repo_id, e.head_repo_id, e.merge_sha
		 FROM upstream_events e JOIN repos r ON r.id = e.repo_id
		 WHERE e.repo_id = $1 AND e.seq > $2 ORDER BY e.seq LIMIT $3`, repoID, after, limit+1)
	if err != nil {
		return nil, fmt.Errorf("list upstream events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Events) == limit {
			page.HasMore = true
			break
		}
		var e domain.UpstreamEvent
		var occurred, recorded int64
		if err := rows.Scan(&e.Seq, &e.ID, &e.Source, &e.Repo, &e.UpstreamRepo, &e.Type, &e.Action, &e.Result, &occurred, &recorded, &e.Backfill,
			&e.Actor, &e.AuthorAssociation, &e.URL, &e.Title, &e.CommitSHA, &e.Branch, &e.HeadRepo, &e.Number, &e.RunID, &e.RunAttempt, &e.Tag, &e.TargetBranch, &e.UpstreamRepoID, &e.HeadRepoID, &e.MergeSHA); err != nil {
			return nil, fmt.Errorf("scan upstream event: %w", err)
		}
		e.OccurredAt, e.RecordedAt = time.Unix(occurred, 0).UTC(), time.Unix(recorded, 0).UTC()
		page.Events = append(page.Events, &e)
		page.NextAfter = e.Seq
	}
	return page, rows.Err()
}

func pruneUpstreamEvents(ctx context.Context, q querier, before time.Time) (int64, error) {
	res, err := q.ExecContext(ctx,
		`DELETE FROM upstream_events WHERE recorded_at < $1
		 AND seq < (SELECT f.last_seq FROM upstream_feeds f WHERE f.repo_id = upstream_events.repo_id)`, before.Unix())
	if err != nil {
		return 0, fmt.Errorf("prune upstream events: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`DELETE FROM upstream_items WHERE NOT active AND updated_at < $1`, before.Unix()); err != nil {
		return 0, fmt.Errorf("prune upstream items: %w", err)
	}
	return res.RowsAffected()
}

// Store methods.

func (s *Store) EnsureUpstreamFeed(ctx context.Context, repoID int64) (*domain.UpstreamFeed, error) {
	return ensureUpstreamFeed(ctx, s.q(), repoID)
}

func (s *Store) DeleteUpstreamFeed(ctx context.Context, repoID int64) error {
	return deleteUpstreamFeed(ctx, s.q(), repoID)
}

func (s *Store) ListUpstreamPollStates(ctx context.Context, repoID int64) ([]*domain.UpstreamPollState, error) {
	return listUpstreamPollStates(ctx, s.q(), repoID)
}

func (s *Store) GetUpstreamItem(ctx context.Context, repoID int64, kind, key string) (*domain.UpstreamItem, error) {
	return getUpstreamItem(ctx, s.q(), repoID, kind, key)
}

func (s *Store) ListActiveUpstreamItems(ctx context.Context, repoID int64, kind string) ([]*domain.UpstreamItem, error) {
	return listActiveUpstreamItems(ctx, s.q(), repoID, kind)
}

func (s *Store) CommitUpstreamPoll(ctx context.Context, c *domain.UpstreamPollCommit) error {
	if err := s.Transaction(ctx, func(tx domain.Store) error {
		return tx.CommitUpstreamPoll(ctx, c)
	}); err != nil {
		return err
	}
	c.Feed.Version++
	return nil
}

func (s *Store) ListUpstreamEvents(ctx context.Context, repoID, after int64, limit int) (*domain.UpstreamEventPage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	return listUpstreamEvents(ctx, tx, repoID, after, limit)
}

func (s *Store) PruneUpstreamEvents(ctx context.Context, before time.Time) (int64, error) {
	return pruneUpstreamEvents(ctx, s.q(), before)
}

// txStore methods.

func (ts *txStore) EnsureUpstreamFeed(ctx context.Context, repoID int64) (*domain.UpstreamFeed, error) {
	return ensureUpstreamFeed(ctx, ts.q(), repoID)
}

func (ts *txStore) DeleteUpstreamFeed(ctx context.Context, repoID int64) error {
	return deleteUpstreamFeed(ctx, ts.q(), repoID)
}

func (ts *txStore) ListUpstreamPollStates(ctx context.Context, repoID int64) ([]*domain.UpstreamPollState, error) {
	return listUpstreamPollStates(ctx, ts.q(), repoID)
}

func (ts *txStore) GetUpstreamItem(ctx context.Context, repoID int64, kind, key string) (*domain.UpstreamItem, error) {
	return getUpstreamItem(ctx, ts.q(), repoID, kind, key)
}

func (ts *txStore) ListActiveUpstreamItems(ctx context.Context, repoID int64, kind string) ([]*domain.UpstreamItem, error) {
	return listActiveUpstreamItems(ctx, ts.q(), repoID, kind)
}

func (ts *txStore) CommitUpstreamPoll(ctx context.Context, c *domain.UpstreamPollCommit) error {
	return commitUpstreamPoll(ctx, ts.q(), c)
}

func (ts *txStore) ListUpstreamEvents(ctx context.Context, repoID, after int64, limit int) (*domain.UpstreamEventPage, error) {
	return listUpstreamEvents(ctx, ts.q(), repoID, after, limit)
}

func (ts *txStore) PruneUpstreamEvents(ctx context.Context, before time.Time) (int64, error) {
	return pruneUpstreamEvents(ctx, ts.q(), before)
}
