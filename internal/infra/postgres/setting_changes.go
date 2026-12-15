package postgres

import (
	"context"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func createSettingChange(ctx context.Context, q querier, c *domain.SettingChange) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO setting_changes (id, setting, actor_id, actor_name, auth_method, old_value, new_value, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		c.ID, c.Key, c.Actor.ID, c.Actor.Name, c.Actor.AuthMethod, c.OldValue, c.NewValue, c.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("insert setting change: %w", err)
	}
	return nil
}

func listSettingChanges(ctx context.Context, q querier, limit int) ([]*domain.SettingChange, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, setting, actor_id, actor_name, auth_method, old_value, new_value, created_at
		 FROM setting_changes ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list setting changes: %w", err)
	}
	defer rows.Close()

	var out []*domain.SettingChange
	for rows.Next() {
		var c domain.SettingChange
		var created int64
		if err := rows.Scan(&c.ID, &c.Key, &c.Actor.ID, &c.Actor.Name, &c.Actor.AuthMethod, &c.OldValue, &c.NewValue, &created); err != nil {
			return nil, fmt.Errorf("scan setting change: %w", err)
		}
		c.CreatedAt = timeOrZero(created)
		out = append(out, &c)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) CreateSettingChange(ctx context.Context, c *domain.SettingChange) error {
	return createSettingChange(ctx, s.q(), c)
}

func (s *Store) ListSettingChanges(ctx context.Context, limit int) ([]*domain.SettingChange, error) {
	return listSettingChanges(ctx, s.q(), limit)
}

// txStore methods.

func (ts *txStore) CreateSettingChange(ctx context.Context, c *domain.SettingChange) error {
	return createSettingChange(ctx, ts.q(), c)
}

func (ts *txStore) ListSettingChanges(ctx context.Context, limit int) ([]*domain.SettingChange, error) {
	return listSettingChanges(ctx, ts.q(), limit)
}
