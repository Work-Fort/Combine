package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

var _ domain.RevisionTransferStore = provisioning{}

const revisionColumns = `offer_id, source_fort_id, source_repo_id, target_fort_id, target_repo_id, peer_principal,
	base_sha, head_sha, head_tree, commits, bundle_sha256, bundle_size, decompressed_bytes, object_count`

// revisionValues returns r in the order of revisionColumns.
func revisionValues(r domain.TransferRevision) ([]any, error) {
	commits, err := json.Marshal(r.Commits)
	return []any{
		r.OfferID, r.SourceFortID, r.SourceRepoID, r.TargetFortID, r.TargetRepoID, r.PeerPrincipal,
		r.BaseSHA, r.HeadSHA, r.HeadTree, string(commits), r.BundleSHA256, r.BundleSize, r.DecompressedBytes, r.ObjectCount,
	}, err
}

// scanRevision reads revisionColumns into r and the columns after them into more.
func scanRevision(row interface{ Scan(...any) error }, r *domain.TransferRevision, more ...any) error {
	var commits string
	err := row.Scan(append([]any{
		&r.OfferID, &r.SourceFortID, &r.SourceRepoID, &r.TargetFortID, &r.TargetRepoID, &r.PeerPrincipal,
		&r.BaseSHA, &r.HeadSHA, &r.HeadTree, &commits, &r.BundleSHA256, &r.BundleSize, &r.DecompressedBytes, &r.ObjectCount,
	}, more...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err == nil {
		err = json.Unmarshal([]byte(commits), &r.Commits)
	}
	if err != nil {
		return fmt.Errorf("read revision transfer: %w", err)
	}
	return nil
}

// AddRevisionOffer implements domain.RevisionTransferStore.
func (p provisioning) AddRevisionOffer(ctx context.Context, o *domain.RevisionOffer) error {
	if err := markRepoUsed(ctx, p.Q, o.RepoID); err != nil {
		return err
	}
	args, err := revisionValues(o.TransferRevision)
	if err != nil {
		return err
	}
	args = append(args, o.RepoID, o.IdempotencyKey, provisioningMillis(o.CreatedAt), provisioningMillis(o.ExpiresAt), provisioningMillis(o.RevokedAt))
	if _, err := p.Q.ExecContext(ctx, `INSERT INTO revision_offers (id, source_fort_id, source_repo_id, target_fort_id, target_repo_id, peer_principal,
			base_sha, head_sha, head_tree, commits, bundle_sha256, bundle_size, decompressed_bytes, object_count,
			repo_id, idempotency_key, created_at, expires_at, revoked_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)`, args...); err != nil {
		return fmt.Errorf("add revision offer: %w", err)
	}
	return nil
}

// GetRevisionOffer implements domain.RevisionTransferStore.
func (p provisioning) GetRevisionOffer(ctx context.Context, id string) (*domain.RevisionOffer, error) {
	var o domain.RevisionOffer
	var created, expires, revoked int64
	err := scanRevision(p.Q.QueryRowContext(ctx, `SELECT id, source_fort_id, source_repo_id, target_fort_id, target_repo_id, peer_principal,
			base_sha, head_sha, head_tree, commits, bundle_sha256, bundle_size, decompressed_bytes, object_count,
			repo_id, idempotency_key, created_at, expires_at, revoked_at
		FROM revision_offers WHERE id = $1`, id), &o.TransferRevision, &o.RepoID, &o.IdempotencyKey, &created, &expires, &revoked)
	if err != nil {
		return nil, err
	}
	o.CreatedAt, o.ExpiresAt, o.RevokedAt = fromMillis(created), fromMillis(expires), fromMillis(revoked)
	return &o, nil
}

// RevokeRevisionOffer implements domain.RevisionTransferStore.
func (p provisioning) RevokeRevisionOffer(ctx context.Context, id string, at time.Time) error {
	if _, err := p.Q.ExecContext(ctx, `UPDATE revision_offers SET revoked_at = $1 WHERE id = $2 AND revoked_at = 0`, provisioningMillis(at), id); err != nil {
		return fmt.Errorf("revoke revision offer: %w", err)
	}
	return nil
}

const revisionImportColumns = revisionColumns + `, id, repo_id, imported_at, promoted, promoted_branch, promoted_by, promoted_at`

// AddRevisionImport implements domain.RevisionTransferStore.
func (p provisioning) AddRevisionImport(ctx context.Context, i *domain.RevisionImport) (bool, error) {
	if err := markRepoUsed(ctx, p.Q, i.RepoID); err != nil {
		return false, err
	}
	args, err := revisionValues(i.TransferRevision)
	if err != nil {
		return false, err
	}
	args = append(args, i.ID, i.RepoID, provisioningMillis(i.ImportedAt), i.Promoted, i.Promotion.Branch, i.Promotion.By, provisioningMillis(i.Promotion.At))
	res, err := p.Q.ExecContext(ctx, `INSERT INTO revision_imports (`+revisionImportColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)
		ON CONFLICT DO NOTHING`, args...)
	return added(res, err, "revision import")
}

func scanImport(row interface{ Scan(...any) error }) (*domain.RevisionImport, error) {
	var i domain.RevisionImport
	var imported, promoted int64
	err := scanRevision(row, &i.TransferRevision, &i.ID, &i.RepoID, &imported, &i.Promoted, &i.Promotion.Branch, &i.Promotion.By, &promoted)
	if err != nil {
		return nil, err
	}
	i.ImportedAt, i.Promotion.At = fromMillis(imported), fromMillis(promoted)
	return &i, nil
}

func (p provisioning) findImport(ctx context.Context, where string, args ...any) (*domain.RevisionImport, error) {
	return scanImport(p.Q.QueryRowContext(ctx, `SELECT `+revisionImportColumns+` FROM revision_imports WHERE `+where, args...))
}

// GetRevisionImport implements domain.RevisionTransferStore.
func (p provisioning) GetRevisionImport(ctx context.Context, repoID int64, id string) (*domain.RevisionImport, error) {
	return p.findImport(ctx, `repo_id = $1 AND id = $2`, repoID, id)
}

// FindRevisionImportByOffer implements domain.RevisionTransferStore.
func (p provisioning) FindRevisionImportByOffer(ctx context.Context, repoID int64, sourceFortID, offerID string) (*domain.RevisionImport, error) {
	return p.findImport(ctx, `repo_id = $1 AND source_fort_id = $2 AND offer_id = $3`, repoID, sourceFortID, offerID)
}

// FindRevisionImport implements domain.RevisionTransferStore.
func (p provisioning) FindRevisionImport(ctx context.Context, repoID int64, r domain.TransferRevision) (*domain.RevisionImport, error) {
	return p.findImport(ctx, `repo_id = $1 AND source_fort_id = $2 AND source_repo_id = $3 AND peer_principal = $4 AND base_sha = $5 AND head_sha = $6`,
		repoID, r.SourceFortID, r.SourceRepoID, r.PeerPrincipal, r.BaseSHA, r.HeadSHA)
}

// ListRevisionImports implements domain.RevisionTransferStore.
func (p provisioning) ListRevisionImports(ctx context.Context, repoID int64, after *domain.RevisionImportPosition, limit int) ([]*domain.RevisionImport, error) {
	where, args := `repo_id = $1`, []any{repoID, limit}
	if after != nil {
		where += ` AND (imported_at < $3 OR imported_at = $3 AND id > $4)`
		args = append(args, provisioningMillis(after.ImportedAt), after.ID)
	}
	rows, err := p.Q.QueryContext(ctx, `SELECT `+revisionImportColumns+` FROM revision_imports WHERE `+where+` ORDER BY imported_at DESC, id LIMIT $2`, args...)
	if err != nil {
		return nil, fmt.Errorf("list revision imports: %w", err)
	}
	defer rows.Close() //nolint: errcheck
	var out []*domain.RevisionImport
	for rows.Next() {
		i, err := scanImport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// SetRevisionImportPromotion implements domain.RevisionTransferStore.
func (p provisioning) SetRevisionImportPromotion(ctx context.Context, repoID int64, id string, to domain.Promotion, done bool) (bool, error) {
	res, err := p.Q.ExecContext(ctx, `UPDATE revision_imports SET promoted = $1, promoted_branch = $2, promoted_by = $3, promoted_at = $4
		WHERE repo_id = $5 AND id = $6 AND NOT promoted`, done, to.Branch, to.By, provisioningMillis(to.At), repoID, id)
	return added(res, err, "promotion")
}

// AddTransferCall implements domain.RevisionTransferStore.
func (p provisioning) AddTransferCall(ctx context.Context, c domain.TransferCall) (bool, error) {
	res, err := p.Q.ExecContext(ctx, `INSERT INTO revision_transfer_calls (kind, caller_id, repo_id, idempotency_key, request, result_id)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, string(c.Kind), c.CallerID, c.RepoID, c.Key, c.Request, c.ResultID)
	return added(res, err, "revision transfer call")
}

// GetTransferCall implements domain.RevisionTransferStore.
func (p provisioning) GetTransferCall(ctx context.Context, kind domain.TransferCallKind, callerID string, repoID int64, key string) (*domain.TransferCall, error) {
	c := domain.TransferCall{Kind: kind, CallerID: callerID, RepoID: repoID, Key: key}
	err := p.Q.QueryRowContext(ctx, `SELECT request, result_id FROM revision_transfer_calls
		WHERE kind = $1 AND caller_id = $2 AND repo_id = $3 AND idempotency_key = $4`, string(kind), callerID, repoID, key).Scan(&c.Request, &c.ResultID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read revision transfer call: %w", err)
	}
	return &c, nil
}
