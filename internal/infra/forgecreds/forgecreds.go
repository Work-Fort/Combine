// Package forgecreds has the SQL for encrypted forge credentials. SQLite and
// PostgreSQL share it: both know numbered $1 parameters, and times are integers.
package forgecreds

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

// Querier is a database or a transaction.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Queries implements domain.ForgeCredentialStore.
type Queries struct {
	Q Querier
	// ForUpdate is added to a SELECT to lock its rows. SQLite needs none: its
	// transactions here take the only write lock when they begin.
	ForUpdate string
}

var _ domain.ForgeCredentialStore = Queries{}

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func list[T any](v []T) string {
	if v == nil {
		v = []T{}
	}
	b, _ := json.Marshal(v) //nolint:errchkjson // strings and numbers only
	return string(b)
}

// one fails with ErrNotFound unless exactly one row was changed.
func one(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return domain.ErrNotFound
}

// LockForgeCredentialState implements domain.ForgeCredentialStore.
func (q Queries) LockForgeCredentialState(ctx context.Context) (*domain.ForgeCredentialState, error) {
	var s domain.ForgeCredentialState
	// The write makes a read-only or recovering database fail here.
	if err := one(q.Q.ExecContext(ctx, `UPDATE forge_credential_state SET generation = generation WHERE id = 1`)); err != nil {
		return nil, err
	}
	err := q.Q.QueryRowContext(ctx, `SELECT generation, change_id, active_key, check_key, check_nonce, check_ciphertext
		FROM forge_credential_state WHERE id = 1`).
		Scan(&s.Generation, &s.ChangeID, &s.ActiveKey, &s.KeyCheck.KeyVersion, &s.KeyCheck.Nonce, &s.KeyCheck.Ciphertext)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// SaveForgeCredentialState implements domain.ForgeCredentialStore.
func (q Queries) SaveForgeCredentialState(ctx context.Context, s *domain.ForgeCredentialState) error {
	return one(q.Q.ExecContext(ctx, `UPDATE forge_credential_state SET generation = $1, change_id = $2, active_key = $3,
		check_key = $4, check_nonce = $5, check_ciphertext = $6 WHERE id = 1`,
		s.Generation, s.ChangeID, s.ActiveKey, s.KeyCheck.KeyVersion, s.KeyCheck.Nonce, s.KeyCheck.Ciphertext))
}

const credentialColumns = `id, owner_issuer, owner_subject, provider, purpose, key_version, nonce, ciphertext, state,
	actions, repositories, revision, operation, blocked, expires_at, created_at, ended_at, ended_reason`

func scanCredential(row interface{ Scan(...any) error }) (*domain.ForgeCredential, error) {
	var c domain.ForgeCredential
	var actions, repos string
	var expires, created, ended int64
	err := row.Scan(&c.ID, &c.Owner.Issuer, &c.Owner.Subject, &c.Provider, &c.Purpose, &c.Secret.KeyVersion, &c.Secret.Nonce,
		&c.Secret.Ciphertext, &c.State, &actions, &repos, &c.Revision, &c.Operation, &c.Blocked, &expires, &created, &ended, &c.EndedReason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := errors.Join(json.Unmarshal([]byte(actions), &c.Actions), json.Unmarshal([]byte(repos), &c.Repositories)); err != nil {
		return nil, err
	}
	c.ExpiresAt, c.CreatedAt, c.EndedAt = fromMillis(expires), fromMillis(created), fromMillis(ended)
	return &c, nil
}

// CreateForgeCredential implements domain.ForgeCredentialStore.
func (q Queries) CreateForgeCredential(ctx context.Context, c *domain.ForgeCredential) error {
	_, err := q.Q.ExecContext(ctx, `INSERT INTO forge_credentials (`+credentialColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		c.ID, c.Owner.Issuer, c.Owner.Subject, c.Provider, string(c.Purpose), c.Secret.KeyVersion, c.Secret.Nonce, c.Secret.Ciphertext,
		string(c.State), list(c.Actions), list(c.Repositories), c.Revision, c.Operation, c.Blocked,
		millis(c.ExpiresAt), millis(c.CreatedAt), millis(c.EndedAt), c.EndedReason)
	return err
}

// LockForgeCredential implements domain.ForgeCredentialStore.
func (q Queries) LockForgeCredential(ctx context.Context, id string) (*domain.ForgeCredential, error) {
	return scanCredential(q.Q.QueryRowContext(ctx, `SELECT `+credentialColumns+` FROM forge_credentials WHERE id = $1`+q.ForUpdate, id))
}

// UpdateForgeCredential implements domain.ForgeCredentialStore. The owner,
// provider and purpose never change.
func (q Queries) UpdateForgeCredential(ctx context.Context, c *domain.ForgeCredential) error {
	return one(q.Q.ExecContext(ctx, `UPDATE forge_credentials SET key_version = $1, nonce = $2, ciphertext = $3, state = $4,
		actions = $5, repositories = $6, revision = $7, operation = $8, blocked = $9, expires_at = $10, ended_at = $11,
		ended_reason = $12 WHERE id = $13`,
		c.Secret.KeyVersion, c.Secret.Nonce, c.Secret.Ciphertext, string(c.State), list(c.Actions), list(c.Repositories),
		c.Revision, c.Operation, c.Blocked, millis(c.ExpiresAt), millis(c.EndedAt), c.EndedReason, c.ID))
}

// ListLiveForgeCredentials implements domain.ForgeCredentialStore.
func (q Queries) ListLiveForgeCredentials(ctx context.Context) ([]*domain.ForgeCredential, error) {
	rows, err := q.Q.QueryContext(ctx, `SELECT `+credentialColumns+` FROM forge_credentials WHERE state <> 'ended' ORDER BY created_at, id`)
	return collect(rows, err, scanCredential)
}

func collect[T any](rows *sql.Rows, err error, scan func(interface{ Scan(...any) error }) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// CountForgeCredentialKeys implements domain.ForgeCredentialStore.
func (q Queries) CountForgeCredentialKeys(ctx context.Context) (map[int64]int64, error) {
	rows, err := q.Q.QueryContext(ctx, `SELECT key_version, COUNT(*) FROM forge_credentials WHERE ciphertext IS NOT NULL GROUP BY key_version`)
	counts, err := collect(rows, err, func(row interface{ Scan(...any) error }) (c [2]int64, err error) {
		err = row.Scan(&c[0], &c[1])
		return c, err
	})
	out := make(map[int64]int64, len(counts))
	for _, c := range counts {
		out[c[0]] = c[1]
	}
	return out, err
}

// EndAllForgeCredentials implements domain.ForgeCredentialStore.
func (q Queries) EndAllForgeCredentials(ctx context.Context, reason string, at time.Time) error {
	if _, err := q.Q.ExecContext(ctx, `UPDATE forge_credential_work SET state = 'cancelled', reason = $1, updated_at = $2
		WHERE state IN ('queued', 'running')`, reason, millis(at)); err != nil {
		return err
	}
	_, err := q.Q.ExecContext(ctx, `UPDATE forge_credentials SET state = 'ended', key_version = 0, nonce = NULL, ciphertext = NULL,
		blocked = '', revision = revision + 1, ended_at = $1, ended_reason = $2 WHERE state <> 'ended'`, millis(at), reason)
	return err
}

const workColumns = `id, credential_id, action, repository, revision, state, session, reason, created_at, updated_at`

func scanWork(row interface{ Scan(...any) error }) (*domain.CredentialWork, error) {
	var w domain.CredentialWork
	var created, updated int64
	err := row.Scan(&w.ID, &w.Credential, &w.Action, &w.Repository, &w.Revision, &w.State, &w.Session, &w.Reason, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	w.Created, w.Updated = fromMillis(created), fromMillis(updated)
	return &w, nil
}

// CreateCredentialWork implements domain.ForgeCredentialStore.
func (q Queries) CreateCredentialWork(ctx context.Context, w *domain.CredentialWork) error {
	_, err := q.Q.ExecContext(ctx, `INSERT INTO forge_credential_work (`+workColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		w.ID, w.Credential, w.Action, w.Repository, w.Revision, string(w.State), w.Session, w.Reason, millis(w.Created), millis(w.Updated))
	return err
}

// GetCredentialWork implements domain.ForgeCredentialStore.
func (q Queries) GetCredentialWork(ctx context.Context, id string) (*domain.CredentialWork, error) {
	return scanWork(q.Q.QueryRowContext(ctx, `SELECT `+workColumns+` FROM forge_credential_work WHERE id = $1`+q.ForUpdate, id))
}

// UpdateCredentialWork implements domain.ForgeCredentialStore.
func (q Queries) UpdateCredentialWork(ctx context.Context, w *domain.CredentialWork) error {
	return one(q.Q.ExecContext(ctx, `UPDATE forge_credential_work SET state = $1, session = $2, reason = $3, updated_at = $4 WHERE id = $5`,
		string(w.State), w.Session, w.Reason, millis(w.Updated), w.ID))
}

// ListOpenCredentialWork implements domain.ForgeCredentialStore.
func (q Queries) ListOpenCredentialWork(ctx context.Context, credential string) ([]*domain.CredentialWork, error) {
	rows, err := q.Q.QueryContext(ctx, `SELECT `+workColumns+` FROM forge_credential_work
		WHERE state IN ('queued', 'running') AND (credential_id = $1 OR $2 = 0) ORDER BY created_at, id`, credential, len(credential))
	return collect(rows, err, scanWork)
}

// SaveCredentialReplica implements domain.ForgeCredentialStore.
func (q Queries) SaveCredentialReplica(ctx context.Context, r *domain.CredentialReplica) error {
	_, err := q.Q.ExecContext(ctx, `INSERT INTO forge_credential_replicas (id, session, key_versions, seen_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (id) DO UPDATE SET session = excluded.session, key_versions = excluded.key_versions, seen_at = excluded.seen_at`,
		r.ID, r.Session, list(r.KeyVersions), millis(r.Seen))
	return err
}

// DeleteCredentialReplica implements domain.ForgeCredentialStore.
func (q Queries) DeleteCredentialReplica(ctx context.Context, id, session string) error {
	_, err := q.Q.ExecContext(ctx, `DELETE FROM forge_credential_replicas WHERE id = $1 AND session = $2`, id, session)
	return err
}

// ListCredentialReplicas implements domain.ForgeCredentialStore.
func (q Queries) ListCredentialReplicas(ctx context.Context) ([]*domain.CredentialReplica, error) {
	rows, err := q.Q.QueryContext(ctx, `SELECT id, session, key_versions, seen_at FROM forge_credential_replicas ORDER BY id`)
	return collect(rows, err, func(row interface{ Scan(...any) error }) (*domain.CredentialReplica, error) {
		var r domain.CredentialReplica
		var keys string
		var seen int64
		if err := row.Scan(&r.ID, &r.Session, &keys, &seen); err != nil {
			return nil, err
		}
		r.Seen = fromMillis(seen)
		return &r, json.Unmarshal([]byte(keys), &r.KeyVersions)
	})
}
