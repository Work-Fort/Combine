package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ForgeGrantStore = provisioning{}

const grantColumns = `id, credential_id, owner_issuer, owner_subject, account_id, account_login, team_id, project_id, repo_id,
	provider, scope, is_new, forge_repo_id, name, visibility, default_branch, actions, eligibility, state, operation, is_import, create_at,
	created_at, pending_until, ended_at, ended_reason, revision, disposed,
	upstream_repo_id, upstream_name, upstream_visibility`

// CreateForgeGrant implements domain.ForgeGrantStore.
func (p provisioning) CreateForgeGrant(ctx context.Context, g *domain.ForgeGrant) error {
	actions, err := json.Marshal(g.Actions)
	if err != nil {
		return err
	}
	_, err = p.Q.ExecContext(ctx, `INSERT INTO forge_grants (`+grantColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31)`,
		g.ID, g.Credential, g.Owner.Issuer, g.Owner.Subject, g.AccountID, g.AccountLogin, g.TeamID, g.ProjectID, g.RepoID,
		g.Provider, g.Scope, g.New, g.ForgeRepoID, g.Name, string(g.Visibility), g.DefaultBranch, string(actions), string(g.Eligibility),
		string(g.State), g.Operation, g.Import, provisioningMillis(g.CreateAt),
		provisioningMillis(g.CreatedAt), provisioningMillis(g.PendingUntil), provisioningMillis(g.EndedAt), g.EndedReason, g.Revision, g.Disposed,
		g.UpstreamRepoID, g.UpstreamName, string(g.UpstreamVisibility))
	if err != nil {
		return fmt.Errorf("create forge grant: %w", err)
	}
	return nil
}

func scanGrant(row interface{ Scan(...any) error }) (*domain.ForgeGrant, error) {
	var g domain.ForgeGrant
	var actions string
	var create, created, until, ended int64
	err := row.Scan(&g.ID, &g.Credential, &g.Owner.Issuer, &g.Owner.Subject, &g.AccountID, &g.AccountLogin, &g.TeamID, &g.ProjectID, &g.RepoID,
		&g.Provider, &g.Scope, &g.New, &g.ForgeRepoID, &g.Name, &g.Visibility, &g.DefaultBranch, &actions, &g.Eligibility,
		&g.State, &g.Operation, &g.Import, &create, &created, &until, &ended, &g.EndedReason, &g.Revision, &g.Disposed,
		&g.UpstreamRepoID, &g.UpstreamName, &g.UpstreamVisibility)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(actions), &g.Actions)
	}
	if err != nil {
		return nil, fmt.Errorf("read forge grant: %w", err)
	}
	g.CreateAt, g.CreatedAt, g.PendingUntil, g.EndedAt = fromMillis(create), fromMillis(created), fromMillis(until), fromMillis(ended)
	return &g, nil
}

func (p provisioning) grants(ctx context.Context, rest string, args ...any) ([]*domain.ForgeGrant, error) {
	rows, err := p.Q.QueryContext(ctx, `SELECT `+grantColumns+` FROM forge_grants `+rest, args...)
	if err != nil {
		return nil, fmt.Errorf("list forge grants: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []*domain.ForgeGrant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// LockForgeGrant implements domain.ForgeGrantStore.
func (p provisioning) LockForgeGrant(ctx context.Context, id string) (*domain.ForgeGrant, error) {
	return scanGrant(p.Q.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM forge_grants WHERE id = $1`+p.ForUpdate, id))
}

// SaveForgeGrant implements domain.ForgeGrantStore.
func (p provisioning) SaveForgeGrant(ctx context.Context, g *domain.ForgeGrant) error {
	actions, err := json.Marshal(g.Actions)
	if err != nil {
		return err
	}
	res, err := p.Q.ExecContext(ctx, `UPDATE forge_grants SET project_id = $1, repo_id = $2, forge_repo_id = $3, name = $4, visibility = $5,
		default_branch = $6, actions = $7, state = $8, operation = $9, is_import = $10, create_at = $11, ended_at = $12, ended_reason = $13,
		revision = $14, disposed = $15, upstream_name = $16, upstream_visibility = $17 WHERE id = $18`,
		g.ProjectID, g.RepoID, g.ForgeRepoID, g.Name, string(g.Visibility), g.DefaultBranch, string(actions), string(g.State), g.Operation, g.Import,
		provisioningMillis(g.CreateAt), provisioningMillis(g.EndedAt), g.EndedReason, g.Revision, g.Disposed,
		g.UpstreamName, string(g.UpstreamVisibility), g.ID)
	return one(res, err, domain.ErrNotFound)
}

// ListForgeGrants implements domain.ForgeGrantStore.
func (p provisioning) ListForgeGrants(ctx context.Context, owner domain.CredentialOwner, after string, limit int) ([]*domain.ForgeGrant, error) {
	if after == "" {
		return p.grants(ctx, `WHERE owner_issuer = $1 AND owner_subject = $2 ORDER BY created_at DESC, id DESC LIMIT $3`, owner.Issuer, owner.Subject, limit)
	}
	return p.grants(ctx, `WHERE owner_issuer = $1 AND owner_subject = $2
		AND (created_at, id) < (SELECT created_at, id FROM forge_grants WHERE id = $3 AND owner_issuer = $1 AND owner_subject = $2)
		ORDER BY created_at DESC, id DESC LIMIT $4`, owner.Issuer, owner.Subject, after, limit)
}

// ListOpenForgeGrants implements domain.ForgeGrantStore.
func (p provisioning) ListOpenForgeGrants(ctx context.Context) ([]*domain.ForgeGrant, error) {
	return p.grants(ctx, `WHERE NOT disposed ORDER BY created_at, id`)
}

// ListRepoForgeGrants implements domain.ForgeGrantStore.
func (p provisioning) ListRepoForgeGrants(ctx context.Context, repoID int64) ([]*domain.ForgeGrant, error) {
	return p.grants(ctx, `WHERE repo_id = $1 AND state = 'active' ORDER BY created_at, id`, repoID)
}
