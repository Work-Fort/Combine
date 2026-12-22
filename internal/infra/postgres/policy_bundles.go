package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func getPolicyBundles(ctx context.Context, q querier) (*domain.PolicyBundles, error) {
	var (
		b                  domain.PolicyBundles
		checked, attempted int64
	)
	if err := q.QueryRowContext(ctx,
		`SELECT data, checked_at, last_attempt_at, last_error FROM policy_bundles WHERE id = 1`,
	).Scan(&b.Data, &checked, &attempted, &b.LastError); err != nil {
		return nil, fmt.Errorf("load policy bundles: %w", err)
	}
	b.CheckedAt, b.LastAttemptAt = timeOrZero(checked), timeOrZero(attempted)
	return &b, nil
}

func replacePolicyBundles(ctx context.Context, q querier, data string, at time.Time) error {
	if _, err := q.ExecContext(ctx,
		`UPDATE policy_bundles SET data = $1, checked_at = $2, last_attempt_at = $3, last_error = '' WHERE id = 1`,
		data, at.Unix(), at.Unix()); err != nil {
		return fmt.Errorf("replace policy bundles: %w", err)
	}
	return nil
}

func recordPolicyBundlesFailure(ctx context.Context, q querier, reason string, at time.Time) error {
	if _, err := q.ExecContext(ctx,
		`UPDATE policy_bundles SET last_attempt_at = $1, last_error = $2 WHERE id = 1`, at.Unix(), reason); err != nil {
		return fmt.Errorf("record policy bundles failure: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) GetPolicyBundles(ctx context.Context) (*domain.PolicyBundles, error) {
	return getPolicyBundles(ctx, s.q())
}

func (s *Store) ReplacePolicyBundles(ctx context.Context, data string, at time.Time) error {
	return replacePolicyBundles(ctx, s.q(), data, at)
}

func (s *Store) RecordPolicyBundlesFailure(ctx context.Context, reason string, at time.Time) error {
	return recordPolicyBundlesFailure(ctx, s.q(), reason, at)
}

// txStore methods.

func (ts *txStore) GetPolicyBundles(ctx context.Context) (*domain.PolicyBundles, error) {
	return getPolicyBundles(ctx, ts.q())
}

func (ts *txStore) ReplacePolicyBundles(ctx context.Context, data string, at time.Time) error {
	return replacePolicyBundles(ctx, ts.q(), data, at)
}

func (ts *txStore) RecordPolicyBundlesFailure(ctx context.Context, reason string, at time.Time) error {
	return recordPolicyBundlesFailure(ctx, ts.q(), reason, at)
}
