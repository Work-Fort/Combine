package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ImportSourceStore = provisioning{}

const importSourceColumns = `ref, owner_issuer, owner_subject, team_id, provider, source_url, source_host, source_owner, source_name, source_repo_id,
	visibility, default_branch, can_push, account_id, account_login, credential_id, credential_revision, operation_id, created_at, expires_at`

// CreateImportSource implements domain.ImportSourceStore.
func (p provisioning) CreateImportSource(ctx context.Context, s *domain.ImportSource) error {
	_, err := p.Q.ExecContext(ctx, `INSERT INTO import_sources (`+importSourceColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20)`,
		s.Ref, s.Owner.Issuer, s.Owner.Subject, s.TeamID, s.Provider, s.URL, s.Repo.Ref.Host, s.Repo.Ref.Owner, s.Repo.Ref.Name, s.Repo.ID,
		string(s.Repo.Visibility), s.Repo.DefaultBranch, s.Repo.CanPush, s.Account.ID, s.Account.Login, s.Credential, s.CredentialRevision, s.OperationID,
		provisioningMillis(s.CreatedAt), provisioningMillis(s.ExpiresAt))
	if err != nil {
		return fmt.Errorf("create import source: %w", err)
	}
	return nil
}

// GetImportSource implements domain.ImportSourceStore.
func (p provisioning) GetImportSource(ctx context.Context, ref string) (*domain.ImportSource, error) {
	var s domain.ImportSource
	var created, expires int64
	err := p.Q.QueryRowContext(ctx, `SELECT `+importSourceColumns+` FROM import_sources WHERE ref = $1`, ref).
		Scan(&s.Ref, &s.Owner.Issuer, &s.Owner.Subject, &s.TeamID, &s.Provider, &s.URL, &s.Repo.Ref.Host, &s.Repo.Ref.Owner, &s.Repo.Ref.Name, &s.Repo.ID,
			&s.Repo.Visibility, &s.Repo.DefaultBranch, &s.Repo.CanPush, &s.Account.ID, &s.Account.Login, &s.Credential, &s.CredentialRevision, &s.OperationID,
			&created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read import source: %w", err)
	}
	s.CreatedAt, s.ExpiresAt = fromMillis(created), fromMillis(expires)
	return &s, nil
}

// UseImportSource implements domain.ImportSourceStore.
func (p provisioning) UseImportSource(ctx context.Context, ref, operationID string, credentialRevision int64) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE import_sources SET operation_id = $1, credential_revision = $2 WHERE ref = $3 AND operation_id = ''`,
		operationID, credentialRevision, ref)
	return one(res, err, domain.ErrNotFound)
}
