package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func marshalScopes(scopes []string) (string, error) {
	if scopes == nil {
		scopes = []string{}
	}
	b, err := json.Marshal(scopes)
	if err != nil {
		return "", fmt.Errorf("marshal scopes: %w", err)
	}
	return string(b), nil
}

func unmarshalScopes(raw string) ([]string, error) {
	if raw == "" {
		return []string{}, nil
	}
	var scopes []string
	if err := json.Unmarshal([]byte(raw), &scopes); err != nil {
		return nil, fmt.Errorf("unmarshal scopes: %w", err)
	}
	if scopes == nil {
		scopes = []string{}
	}
	return scopes, nil
}

func nullTimePtr(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time
	return &t
}

func scanAPIKey(row interface{ Scan(dest ...any) error }) (*domain.APIKey, error) {
	var k domain.APIKey
	var scopesRaw string
	var expiresAt, lastUsedAt, revokedAt sql.NullTime
	if err := row.Scan(
		&k.ID,
		&k.IdentityID,
		&k.Name,
		&k.KeyPrefix,
		&k.KeyHash,
		&scopesRaw,
		&expiresAt,
		&lastUsedAt,
		&revokedAt,
		&k.CreatedAt,
	); err != nil {
		return nil, err
	}
	scopes, err := unmarshalScopes(scopesRaw)
	if err != nil {
		return nil, err
	}
	k.Scopes = scopes
	k.ExpiresAt = nullTimePtr(expiresAt)
	k.LastUsedAt = nullTimePtr(lastUsedAt)
	k.RevokedAt = nullTimePtr(revokedAt)
	return &k, nil
}

func createAPIKey(ctx context.Context, q querier, key *domain.APIKey) (*domain.APIKey, error) {
	if key == nil {
		return nil, fmt.Errorf("nil api key")
	}
	scopesRaw, err := marshalScopes(key.Scopes)
	if err != nil {
		return nil, err
	}
	var expiresVal any
	if key.ExpiresAt != nil {
		expiresVal = key.ExpiresAt.UTC()
	}

	out := *key
	if out.Scopes == nil {
		out.Scopes = []string{}
	}
	row := q.QueryRowContext(ctx,
		`INSERT INTO api_keys (identity_id, name, key_prefix, key_hash, scopes, expires_at, principal_kind, principal_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 RETURNING id, created_at`,
		key.IdentityID, key.Name, key.KeyPrefix, key.KeyHash, scopesRaw, expiresVal,
		key.Principal.Kind, key.Principal.ID,
	)
	if err := row.Scan(&out.ID, &out.CreatedAt); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: api key", domain.ErrAlreadyExists)
		}
		return nil, err
	}
	return &out, nil
}

// getAPIKey loads the key whose column, "key_hash" or "id", equals value.
func getAPIKey(ctx context.Context, q querier, column string, value any) (*domain.APIKey, *domain.Identity, error) {
	row := q.QueryRowContext(ctx,
		`SELECT k.id, k.identity_id, k.name, k.key_prefix, k.key_hash, k.scopes,
		        k.expires_at, k.last_used_at, k.revoked_at, k.created_at, k.principal_kind, k.principal_id,
		        i.id, i.username, i.display_name, i.type, i.is_admin, i.created_at, i.updated_at
		 FROM api_keys k
		 INNER JOIN identities i ON i.id = k.identity_id
		 WHERE k.`+column+` = ?`,
		value,
	)
	var k domain.APIKey
	var ident domain.Identity
	var scopesRaw string
	var expiresAt, lastUsedAt, revokedAt sql.NullTime
	if err := row.Scan(
		&k.ID, &k.IdentityID, &k.Name, &k.KeyPrefix, &k.KeyHash, &scopesRaw,
		&expiresAt, &lastUsedAt, &revokedAt, &k.CreatedAt, &k.Principal.Kind, &k.Principal.ID,
		&ident.ID, &ident.Username, &ident.DisplayName, &ident.Type, &ident.IsAdmin, &ident.CreatedAt, &ident.UpdatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil, domain.ErrAPIKeyNotFound
		}
		return nil, nil, err
	}
	scopes, err := unmarshalScopes(scopesRaw)
	if err != nil {
		return nil, nil, err
	}
	k.Scopes = scopes
	k.ExpiresAt = nullTimePtr(expiresAt)
	k.LastUsedAt = nullTimePtr(lastUsedAt)
	k.RevokedAt = nullTimePtr(revokedAt)
	return &k, &ident, nil
}

func listAPIKeysByIdentity(ctx context.Context, q querier, identityID string) ([]*domain.APIKey, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, identity_id, name, key_prefix, key_hash, scopes,
		        expires_at, last_used_at, revoked_at, created_at
		 FROM api_keys
		 WHERE identity_id = ?
		 ORDER BY id ASC`,
		identityID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*domain.APIKey
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func revokeAPIKey(ctx context.Context, q querier, identityID string, keyID int64) error {
	res, err := q.ExecContext(ctx,
		`UPDATE api_keys SET revoked_at = datetime('now')
		 WHERE id = ? AND identity_id = ? AND revoked_at IS NULL`,
		keyID, identityID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return domain.ErrAPIKeyNotFound
	}
	return nil
}

func touchAPIKeyLastUsed(ctx context.Context, q querier, keyID int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE api_keys SET last_used_at = datetime('now') WHERE id = ?`,
		keyID,
	)
	return err
}

// Store methods.

func (s *Store) CreateAPIKey(ctx context.Context, key *domain.APIKey) (*domain.APIKey, error) {
	return createAPIKey(ctx, s.q(), key)
}

func (s *Store) GetAPIKeyByHash(ctx context.Context, keyHash string) (*domain.APIKey, *domain.Identity, error) {
	return getAPIKey(ctx, s.q(), "key_hash", keyHash)
}

func (s *Store) GetAPIKey(ctx context.Context, keyID int64) (*domain.APIKey, *domain.Identity, error) {
	return getAPIKey(ctx, s.q(), "id", keyID)
}

func (s *Store) ListAPIKeysByIdentity(ctx context.Context, identityID string) ([]*domain.APIKey, error) {
	return listAPIKeysByIdentity(ctx, s.q(), identityID)
}

func (s *Store) RevokeAPIKey(ctx context.Context, identityID string, keyID int64) error {
	return revokeAPIKey(ctx, s.q(), identityID, keyID)
}

func (s *Store) TouchAPIKeyLastUsed(ctx context.Context, keyID int64) error {
	return touchAPIKeyLastUsed(ctx, s.q(), keyID)
}

// txStore methods.

func (ts *txStore) CreateAPIKey(ctx context.Context, key *domain.APIKey) (*domain.APIKey, error) {
	return createAPIKey(ctx, ts.q(), key)
}

func (ts *txStore) GetAPIKeyByHash(ctx context.Context, keyHash string) (*domain.APIKey, *domain.Identity, error) {
	return getAPIKey(ctx, ts.q(), "key_hash", keyHash)
}

func (ts *txStore) GetAPIKey(ctx context.Context, keyID int64) (*domain.APIKey, *domain.Identity, error) {
	return getAPIKey(ctx, ts.q(), "id", keyID)
}

func (ts *txStore) ListAPIKeysByIdentity(ctx context.Context, identityID string) ([]*domain.APIKey, error) {
	return listAPIKeysByIdentity(ctx, ts.q(), identityID)
}

func (ts *txStore) RevokeAPIKey(ctx context.Context, identityID string, keyID int64) error {
	return revokeAPIKey(ctx, ts.q(), identityID, keyID)
}

func (ts *txStore) TouchAPIKeyLastUsed(ctx context.Context, keyID int64) error {
	return touchAPIKeyLastUsed(ctx, ts.q(), keyID)
}
