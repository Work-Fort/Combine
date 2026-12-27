package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.ContributionStore = provisioning{}

// GetContribution implements domain.ContributionStore.
func (p provisioning) GetContribution(ctx context.Context, repoID int64) (*domain.RepoContribution, error) {
	c := &domain.RepoContribution{RepoID: repoID}
	err := p.Q.QueryRowContext(ctx, `SELECT provider, upstream_repo_id, fork_repo_id, upstream_base_ref, upstream_name, fork_name,
		upstream_visibility, fork_visibility, fork_verified, account_id, account_login, revision FROM repo_contributions WHERE repo_id = $1`, repoID).
		Scan(&c.Provider, &c.UpstreamRepoID, &c.ForkRepoID, &c.UpstreamBaseRef, &c.UpstreamName, &c.ForkName,
			&c.UpstreamVisibility, &c.ForkVisibility, &c.ForkVerified, &c.AccountID, &c.AccountLogin, &c.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read contribution: %w", err)
	}
	return c, nil
}

// SaveContribution implements domain.ContributionStore.
func (p provisioning) SaveContribution(ctx context.Context, c *domain.RepoContribution) error {
	_, err := p.Q.ExecContext(ctx, `INSERT INTO repo_contributions (repo_id, provider, upstream_repo_id, fork_repo_id, upstream_base_ref,
		upstream_name, fork_name, upstream_visibility, fork_visibility, fork_verified, account_id, account_login, revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT (repo_id) DO UPDATE SET upstream_name = excluded.upstream_name, fork_name = excluded.fork_name,
			upstream_visibility = excluded.upstream_visibility, fork_visibility = excluded.fork_visibility,
			fork_verified = excluded.fork_verified, account_id = excluded.account_id, account_login = excluded.account_login,
			revision = excluded.revision`,
		c.RepoID, c.Provider, c.UpstreamRepoID, c.ForkRepoID, c.UpstreamBaseRef, c.UpstreamName, c.ForkName,
		string(c.UpstreamVisibility), string(c.ForkVisibility), c.ForkVerified, c.AccountID, c.AccountLogin, c.Revision)
	if err != nil {
		return fmt.Errorf("save contribution: %w", err)
	}
	return nil
}

// TrackContributionPR implements domain.ContributionStore.
func (p provisioning) TrackContributionPR(ctx context.Context, pr *domain.ContributionPR) error {
	_, err := p.Q.ExecContext(ctx, `INSERT INTO contribution_pull_requests (repo_id, number, head_branch, head_sha, base_ref, is_open,
		checked_at, etag, etag_request) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (repo_id, number) DO NOTHING`,
		pr.RepoID, pr.Number, pr.HeadBranch, pr.HeadSHA, pr.BaseRef, pr.Open, provisioningMillis(pr.CheckedAt), pr.Validator.ETag, pr.Validator.Request)
	if err != nil {
		return fmt.Errorf("track pull request: %w", err)
	}
	return nil
}

// SaveContributionPR implements domain.ContributionStore.
func (p provisioning) SaveContributionPR(ctx context.Context, pr *domain.ContributionPR) error {
	res, err := p.Q.ExecContext(ctx, `UPDATE contribution_pull_requests SET head_sha = $1, base_ref = $2, is_open = $3, checked_at = $4,
		etag = $5, etag_request = $6 WHERE repo_id = $7 AND number = $8`,
		pr.HeadSHA, pr.BaseRef, pr.Open, provisioningMillis(pr.CheckedAt), pr.Validator.ETag, pr.Validator.Request, pr.RepoID, pr.Number)
	return one(res, err, domain.ErrNotFound)
}

// ListContributionPRs implements domain.ContributionStore.
func (p provisioning) ListContributionPRs(ctx context.Context, repoID int64) ([]*domain.ContributionPR, error) {
	rows, err := p.Q.QueryContext(ctx, `SELECT number, head_branch, head_sha, base_ref, is_open, checked_at, etag, etag_request
		FROM contribution_pull_requests WHERE repo_id = $1 AND is_open ORDER BY checked_at, number`, repoID)
	if err != nil {
		return nil, fmt.Errorf("list tracked pull requests: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []*domain.ContributionPR
	for rows.Next() {
		pr, checked := &domain.ContributionPR{RepoID: repoID}, int64(0)
		if err := rows.Scan(&pr.Number, &pr.HeadBranch, &pr.HeadSHA, &pr.BaseRef, &pr.Open, &checked, &pr.Validator.ETag, &pr.Validator.Request); err != nil {
			return nil, fmt.Errorf("read tracked pull request: %w", err)
		}
		pr.CheckedAt = fromMillis(checked)
		out = append(out, pr)
	}
	return out, rows.Err()
}
