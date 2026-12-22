package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Combine/internal/domain"
)

func hasWebBundleReceipt(ctx context.Context, q querier, projectID, gameID, sourceSHA, digest string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM web_bundle_receipts WHERE project_id = $1 AND game_id = $2 AND source_sha = $3 AND digest = $4`,
		projectID, gameID, sourceSHA, digest).Scan(&n); err != nil {
		return false, fmt.Errorf("find web bundle receipt: %w", err)
	}
	return n > 0, nil
}

const webBundlePromotionColumns = `project_id, game_id, channel, revision, source_sha, digest, promoted_by, promoted_at`

func getWebBundlePromotion(ctx context.Context, q querier, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	var p domain.WebBundlePromotion
	var at int64
	err := q.QueryRowContext(ctx,
		`SELECT `+webBundlePromotionColumns+` FROM web_bundle_promotions
		 WHERE project_id = $1 AND game_id = $2 AND channel = $3 ORDER BY revision DESC LIMIT 1`,
		c.ProjectID, c.GameID, c.Channel).
		Scan(&p.ProjectID, &p.GameID, &p.Channel, &p.Revision, &p.SourceSHA, &p.Digest, &p.PromotedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get web bundle promotion: %w", err)
	}
	p.PromotedAt = time.Unix(at, 0).UTC()
	return &p, nil
}

func createWebBundlePromotion(ctx context.Context, q querier, p *domain.WebBundlePromotion) error {
	_, err := q.ExecContext(ctx,
		`INSERT INTO web_bundle_promotions (`+webBundlePromotionColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		p.ProjectID, p.GameID, p.Channel, p.Revision, p.SourceSHA, p.Digest, p.PromotedBy, p.PromotedAt.Unix())
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	if err != nil {
		return fmt.Errorf("insert web bundle promotion: %w", err)
	}
	return nil
}

// Store methods.

func (s *Store) HasWebBundleReceipt(ctx context.Context, projectID, gameID, sourceSHA, digest string) (bool, error) {
	return hasWebBundleReceipt(ctx, s.q(), projectID, gameID, sourceSHA, digest)
}

func (s *Store) GetWebBundlePromotion(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	return getWebBundlePromotion(ctx, s.q(), c)
}

func (s *Store) CreateWebBundlePromotion(ctx context.Context, p *domain.WebBundlePromotion) error {
	return createWebBundlePromotion(ctx, s.q(), p)
}

// txStore methods.

func (ts *txStore) HasWebBundleReceipt(ctx context.Context, projectID, gameID, sourceSHA, digest string) (bool, error) {
	return hasWebBundleReceipt(ctx, ts.q(), projectID, gameID, sourceSHA, digest)
}

func (ts *txStore) GetWebBundlePromotion(ctx context.Context, c domain.WebBundleChannel) (*domain.WebBundlePromotion, error) {
	return getWebBundlePromotion(ctx, ts.q(), c)
}

func (ts *txStore) CreateWebBundlePromotion(ctx context.Context, p *domain.WebBundlePromotion) error {
	return createWebBundlePromotion(ctx, ts.q(), p)
}
