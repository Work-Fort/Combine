package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func getTeamDirectory(ctx context.Context, q querier) (*domain.TeamDirectory, error) {
	var (
		d                  domain.TeamDirectory
		teams              string
		checked, attempted int64
	)
	if err := q.QueryRowContext(ctx,
		`SELECT etag, teams, checked_at, last_attempt_at, last_error FROM team_directory WHERE id = 1`,
	).Scan(&d.ETag, &teams, &checked, &attempted, &d.LastError); err != nil {
		return nil, fmt.Errorf("load team directory: %w", err)
	}
	if err := json.Unmarshal([]byte(teams), &d.Teams); err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrInvalidTeamDirectory, err)
	}
	d.CheckedAt, d.LastAttemptAt = timeOrZero(checked), timeOrZero(attempted)
	return &d, nil
}

func replaceTeamDirectory(ctx context.Context, q querier, etag string, teams []domain.Team, at time.Time) error {
	if teams == nil {
		teams = []domain.Team{}
	}
	data, err := json.Marshal(teams)
	if err != nil {
		return fmt.Errorf("encode team directory: %w", err)
	}
	if _, err := q.ExecContext(ctx,
		`UPDATE team_directory SET etag = $1, teams = $2, checked_at = $3, last_attempt_at = $4, last_error = '' WHERE id = 1`,
		etag, string(data), at.Unix(), at.Unix()); err != nil {
		return fmt.Errorf("replace team directory: %w", err)
	}
	return nil
}

func confirmTeamDirectory(ctx context.Context, q querier, etag string, at time.Time) error {
	res, err := q.ExecContext(ctx,
		`UPDATE team_directory SET checked_at = $1, last_attempt_at = $2, last_error = '' WHERE id = 1 AND etag = $3 AND checked_at > 0`,
		at.Unix(), at.Unix(), etag)
	if err != nil {
		return fmt.Errorf("confirm team directory: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("confirm team directory: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: team directory with ETag %q", domain.ErrNotFound, etag)
	}
	return nil
}

func recordTeamSyncFailure(ctx context.Context, q querier, reason string, at time.Time) error {
	if _, err := q.ExecContext(ctx,
		`UPDATE team_directory SET last_attempt_at = $1, last_error = $2 WHERE id = 1`, at.Unix(), reason); err != nil {
		return fmt.Errorf("record team sync failure: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) GetTeamDirectory(ctx context.Context) (*domain.TeamDirectory, error) {
	return getTeamDirectory(ctx, s.q())
}

func (s *Store) ReplaceTeamDirectory(ctx context.Context, etag string, teams []domain.Team, at time.Time) error {
	return replaceTeamDirectory(ctx, s.q(), etag, teams, at)
}

func (s *Store) ConfirmTeamDirectory(ctx context.Context, etag string, at time.Time) error {
	return confirmTeamDirectory(ctx, s.q(), etag, at)
}

func (s *Store) RecordTeamSyncFailure(ctx context.Context, reason string, at time.Time) error {
	return recordTeamSyncFailure(ctx, s.q(), reason, at)
}

// txStore methods.

func (ts *txStore) GetTeamDirectory(ctx context.Context) (*domain.TeamDirectory, error) {
	return getTeamDirectory(ctx, ts.q())
}

func (ts *txStore) ReplaceTeamDirectory(ctx context.Context, etag string, teams []domain.Team, at time.Time) error {
	return replaceTeamDirectory(ctx, ts.q(), etag, teams, at)
}

func (ts *txStore) ConfirmTeamDirectory(ctx context.Context, etag string, at time.Time) error {
	return confirmTeamDirectory(ctx, ts.q(), etag, at)
}

func (ts *txStore) RecordTeamSyncFailure(ctx context.Context, reason string, at time.Time) error {
	return recordTeamSyncFailure(ctx, ts.q(), reason, at)
}
