package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

func getNetworkSettings(ctx context.Context, q querier) (*domain.NetworkSettings, error) {
	var n domain.NetworkSettings
	err := q.QueryRowContext(ctx, `SELECT http_proxy, https_proxy, no_proxy, ca_bundle FROM network_settings WHERE id = 1`).
		Scan(&n.HTTPProxy, &n.HTTPSProxy, &n.NoProxy, &n.CABundle)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: network settings", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read network settings: %w", err)
	}
	return &n, nil
}

func saveNetworkSettings(ctx context.Context, q querier, n *domain.NetworkSettings) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO network_settings (id, http_proxy, https_proxy, no_proxy, ca_bundle) VALUES (1, $1, $2, $3, $4)
		 ON CONFLICT (id) DO UPDATE SET http_proxy = excluded.http_proxy, https_proxy = excluded.https_proxy,
		 no_proxy = excluded.no_proxy, ca_bundle = excluded.ca_bundle`,
		n.HTTPProxy, n.HTTPSProxy, n.NoProxy, n.CABundle); err != nil {
		return fmt.Errorf("save network settings: %w", err)
	}
	return nil
}

func createNetworkSettingsChange(ctx context.Context, q querier, c *domain.NetworkSettingsChange) error {
	if _, err := q.ExecContext(ctx,
		`INSERT INTO network_setting_changes (id, actor_id, actor_name, auth_method, created_at) VALUES ($1, $2, $3, $4, $5)`,
		c.ID, c.Actor.ID, c.Actor.Name, c.Actor.AuthMethod, c.CreatedAt.Unix()); err != nil {
		return fmt.Errorf("insert network settings change: %w", err)
	}
	return nil
}

func listNetworkSettingsChanges(ctx context.Context, q querier, limit int) ([]*domain.NetworkSettingsChange, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, actor_id, actor_name, auth_method, created_at
		 FROM network_setting_changes ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list network settings changes: %w", err)
	}
	defer rows.Close()

	var out []*domain.NetworkSettingsChange
	for rows.Next() {
		var c domain.NetworkSettingsChange
		var created int64
		if err := rows.Scan(&c.ID, &c.Actor.ID, &c.Actor.Name, &c.Actor.AuthMethod, &created); err != nil {
			return nil, fmt.Errorf("scan network settings change: %w", err)
		}
		c.CreatedAt = timeOrZero(created)
		out = append(out, &c)
	}
	return out, rows.Err()
}

// Store methods.

func (s *Store) GetNetworkSettings(ctx context.Context) (*domain.NetworkSettings, error) {
	return getNetworkSettings(ctx, s.q())
}

func (s *Store) SaveNetworkSettings(ctx context.Context, n *domain.NetworkSettings) error {
	return saveNetworkSettings(ctx, s.q(), n)
}

func (s *Store) CreateNetworkSettingsChange(ctx context.Context, c *domain.NetworkSettingsChange) error {
	return createNetworkSettingsChange(ctx, s.q(), c)
}

func (s *Store) ListNetworkSettingsChanges(ctx context.Context, limit int) ([]*domain.NetworkSettingsChange, error) {
	return listNetworkSettingsChanges(ctx, s.q(), limit)
}

// txStore methods.

func (ts *txStore) GetNetworkSettings(ctx context.Context) (*domain.NetworkSettings, error) {
	return getNetworkSettings(ctx, ts.q())
}

func (ts *txStore) SaveNetworkSettings(ctx context.Context, n *domain.NetworkSettings) error {
	return saveNetworkSettings(ctx, ts.q(), n)
}

func (ts *txStore) CreateNetworkSettingsChange(ctx context.Context, c *domain.NetworkSettingsChange) error {
	return createNetworkSettingsChange(ctx, ts.q(), c)
}

func (ts *txStore) ListNetworkSettingsChanges(ctx context.Context, limit int) ([]*domain.NetworkSettingsChange, error) {
	return listNetworkSettingsChanges(ctx, ts.q(), limit)
}
