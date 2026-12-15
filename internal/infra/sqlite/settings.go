package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/Work-Fort/Combine/internal/domain"
)

func getAnonAccess(ctx context.Context, q querier) (domain.AccessLevel, error) {
	var level string
	row := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'anon_access'`)
	if err := row.Scan(&level); err != nil {
		if err == sql.ErrNoRows {
			return domain.NoAccess, fmt.Errorf("%w: anon_access", domain.ErrNotFound)
		}
		return domain.NoAccess, err
	}
	return domain.ParseAccessLevel(level), nil
}

func setAnonAccess(ctx context.Context, q querier, level domain.AccessLevel) error {
	_, err := q.ExecContext(ctx,
		`UPDATE settings SET value = ?, updated_at = CURRENT_TIMESTAMP WHERE key = 'anon_access'`,
		level.String())
	return err
}

func getAllowKeylessAccess(ctx context.Context, q querier) (bool, error) {
	var value string
	row := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'allow_keyless'`)
	if err := row.Scan(&value); err != nil {
		if err == sql.ErrNoRows {
			return false, fmt.Errorf("%w: allow_keyless", domain.ErrNotFound)
		}
		return false, err
	}
	b, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("parse allow_keyless %q: %w", value, err)
	}
	return b, nil
}

func setAllowKeylessAccess(ctx context.Context, q querier, allow bool) error {
	_, err := q.ExecContext(ctx,
		`UPDATE settings SET value = ?, updated_at = CURRENT_TIMESTAMP WHERE key = 'allow_keyless'`,
		strconv.FormatBool(allow))
	return err
}

func getSetting(ctx context.Context, q querier, key string) (string, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: setting %s", domain.ErrNotFound, key)
	}
	return value, err
}

func setSetting(ctx context.Context, q querier, key, value string) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value)
	return err
}

// Store methods.

func (s *Store) GetAnonAccess(ctx context.Context) (domain.AccessLevel, error) {
	return getAnonAccess(ctx, s.q())
}

func (s *Store) SetAnonAccess(ctx context.Context, level domain.AccessLevel) error {
	return setAnonAccess(ctx, s.q(), level)
}

func (s *Store) GetAllowKeylessAccess(ctx context.Context) (bool, error) {
	return getAllowKeylessAccess(ctx, s.q())
}

func (s *Store) SetAllowKeylessAccess(ctx context.Context, allow bool) error {
	return setAllowKeylessAccess(ctx, s.q(), allow)
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, error) {
	return getSetting(ctx, s.q(), key)
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	return setSetting(ctx, s.q(), key, value)
}

// txStore methods.

func (ts *txStore) GetAnonAccess(ctx context.Context) (domain.AccessLevel, error) {
	return getAnonAccess(ctx, ts.q())
}

func (ts *txStore) SetAnonAccess(ctx context.Context, level domain.AccessLevel) error {
	return setAnonAccess(ctx, ts.q(), level)
}

func (ts *txStore) GetAllowKeylessAccess(ctx context.Context) (bool, error) {
	return getAllowKeylessAccess(ctx, ts.q())
}

func (ts *txStore) SetAllowKeylessAccess(ctx context.Context, allow bool) error {
	return setAllowKeylessAccess(ctx, ts.q(), allow)
}

func (ts *txStore) GetSetting(ctx context.Context, key string) (string, error) {
	return getSetting(ctx, ts.q(), key)
}

func (ts *txStore) SetSetting(ctx context.Context, key, value string) error {
	return setSetting(ctx, ts.q(), key, value)
}
